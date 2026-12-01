package guide_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/check"
	"github.com/sfdeloach/lineup/internal/dbtest"
	"github.com/sfdeloach/lineup/internal/guide"
)

var ctx = context.Background()

// GEN-9: 20 morning, 6 evening and 1 standby guide, each with its parts.
func TestEveryPositionHasAGuide(t *testing.T) {
	d := dbtest.New(t)
	ps, err := guide.List(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) != 4+20+6 {
		t.Fatalf("got %d parts, want 30", len(ps))
	}
	for _, p := range ps {
		if p.Body == "" || p.Body != p.Default || p.Edited {
			t.Errorf("%s: want its default text, got %+v", p.Key, p)
		}
	}
	for code, shared := range map[string]string{
		"L1": guide.Stack, "W9": guide.Stack, "L10": guide.Ten, "W10": guide.Ten,
		"LT": guide.Evening, "WC": guide.Evening,
	} {
		g, err := guide.For(ctx, d, code)
		if err != nil {
			t.Fatal(err)
		}
		if g.Shared.Key != shared || g.Own == nil || g.Own.Key != code || g.Position.Code != code {
			t.Errorf("%s: got shared %q own %+v", code, g.Shared.Key, g.Own)
		}
	}
	g, err := guide.For(ctx, d, guide.Standby)
	if err != nil || g.Position != nil || g.Own != nil || g.Shared.Key != guide.Standby {
		t.Errorf("standby guide: %+v, %v", g, err)
	}
	if _, err := guide.For(ctx, d, "X1"); !errors.Is(err, guide.ErrNoPart) {
		t.Errorf("unknown position: %v", err)
	}
	if _, err := guide.Get(ctx, d, "nonsense"); !errors.Is(err, guide.ErrNoPart) {
		t.Errorf("unknown key: %v", err)
	}
}

// Transept duties come from SPEC §1.4.
func TestTranseptDefaults(t *testing.T) {
	d := dbtest.New(t)
	lt, _ := guide.Get(ctx, d, "LT")
	wt, _ := guide.Get(ctx, d, "WT")
	if !strings.Contains(lt.Body, "pastor in the pulpit") || !strings.Contains(wt.Body, "organist") {
		t.Errorf("transept duties missing: %q / %q", lt.Body, wt.Body)
	}
}

// NFR-14: no default text names anyone in the invented seed, or anyone
// at all ("Elder", "Deacon", "Pastor" followed by a name).
func TestDefaultsNameNobody(t *testing.T) {
	d := dbtest.New(t)
	raw, err := os.ReadFile(filepath.Join(dbtest.RepoRoot(t), "testdata", "seed.json"))
	if err != nil {
		t.Fatal(err)
	}
	var seed map[string]json.RawMessage
	if err := json.Unmarshal(raw, &seed); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, k := range []string{"officers", "staff"} {
		var people []struct{ Name string }
		json.Unmarshal(seed[k], &people)
		for _, p := range people {
			names = append(names, p.Name)
		}
	}
	if len(names) == 0 {
		t.Fatal("no seed names read")
	}
	ps, _ := guide.List(ctx, d)
	for _, p := range ps {
		for _, n := range names {
			last := n[strings.LastIndex(n, " ")+1:]
			if strings.Contains(p.Default, last) {
				t.Errorf("%s names %q", p.Key, last)
			}
		}
	}
}

func TestSaveAndReset(t *testing.T) {
	d := dbtest.New(t)
	now := time.Date(2026, 12, 1, 15, 0, 0, 0, time.UTC)
	p, changed, err := guide.Save(ctx, d, "L3", "Serve rows 1 to 4.\r\n\r\n- Mind the step  ", "admin-ui", now)
	if err != nil || !changed {
		t.Fatalf("save: %v %v", changed, err)
	}
	if p.Body != "Serve rows 1 to 4.\n\n- Mind the step" {
		t.Errorf("not normalized: %q", p.Body)
	}
	got, _ := guide.Get(ctx, d, "L3")
	if !got.Edited || got.Body != p.Body || got.UpdatedBy != "admin-ui" || !got.UpdatedAt.Equal(now) {
		t.Errorf("get after save: %+v", got)
	}
	if _, changed, _ := guide.Save(ctx, d, "L3", p.Body, "admin-ui", now); changed {
		t.Error("saving the same text reported a change")
	}
	var ce *check.Error
	if _, _, err := guide.Save(ctx, d, "L3", "  \n ", "admin-ui", now); !errors.As(err, &ce) || ce.Problems["body"] == "" {
		t.Errorf("empty text: %v", err)
	}
	if _, _, err := guide.Save(ctx, d, "L3", strings.Repeat("x", guide.MaxLen+1), "admin-ui", now); !errors.As(err, &ce) {
		t.Errorf("long text: %v", err)
	}
	if _, _, err := guide.Save(ctx, d, "Z9", "text", "admin-ui", now); !errors.Is(err, guide.ErrNoPart) {
		t.Errorf("unknown key: %v", err)
	}
	if was, err := guide.Reset(ctx, d, "L3"); err != nil || !was {
		t.Fatalf("reset: %v %v", was, err)
	}
	got, _ = guide.Get(ctx, d, "L3")
	if got.Edited || got.Body != got.Default {
		t.Errorf("after reset: %+v", got)
	}
	if was, _ := guide.Reset(ctx, d, "L3"); was {
		t.Error("resetting a default part reported a change")
	}
}

func TestRender(t *testing.T) {
	in := "Line one\nline two.\n\n1. First\n2. Second <b>\n\n- a\n- b\nAfter <script>alert(1)</script>\n\n- c"
	want := []guide.Block{
		{Kind: guide.Paragraph, Text: "Line one line two."},
		{Kind: guide.Steps, Items: []string{"First", "Second <b>"}},
		{Kind: guide.Bullets, Items: []string{"a", "b"}},
		{Kind: guide.Paragraph, Text: "After <script>alert(1)</script>"},
		{Kind: guide.Bullets, Items: []string{"c"}},
	}
	if got := guide.Render(in); !reflect.DeepEqual(got, want) {
		t.Errorf("got  %#v\nwant %#v", got, want)
	}
	// Two step lists split by a blank line stay two lists; "1999. x" and
	// "3.5 bread" are not steps.
	got := guide.Render("1. a\n\n2. b\n\n1999. x\n3.5 bread")
	if len(got) != 3 || got[0].Kind != guide.Steps || got[1].Kind != guide.Steps || got[2].Kind != guide.Paragraph {
		t.Errorf("got %#v", got)
	}
	if guide.Render("") != nil {
		t.Error("empty text gives blocks")
	}
}
