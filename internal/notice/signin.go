package notice

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/sfdeloach/lineup/internal/auth"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/person"
)

// Sign-in (ACC-4, ACC-6).
const (
	KindSignIn       = auth.Kind       // the single-use sign-in link
	KindRecoveryUsed = "recovery-used" // a recovery code was used to sign in
)

// EnqueueRecoveryUsed tells an administrator that one of his recovery
// codes was used, and how many are left (ACC-6). If it wasn't him, he
// knows to act. key makes it unique per use.
func EnqueueRecoveryUsed(ctx context.Context, q outbox.Querier, p person.Ref, left int, key string, now time.Time) error {
	payload := fmt.Appendf(nil, `{"left":%d}`, left)
	_, err := outbox.Enqueue(ctx, q, outbox.Item{SendKey: "recovery-used:" + key, Channel: outbox.Email,
		Kind: KindRecoveryUsed, To: p, Payload: payload}, now)
	return err
}

// composeSignIn makes the link's token as the email is sent, so its 15
// minutes start now (auth.Issue).
func (c Composer) composeSignIn(ctx context.Context, tx *sql.Tx, it outbox.Item, o person.Person, p Payload) (Notice, error) {
	now := c.now()
	tok, ref, err := auth.Issue(ctx, tx, p.LinkID, now)
	if err != nil {
		return Notice{}, err
	}
	if ref != o.Ref {
		return Notice{}, fmt.Errorf("notice: sign-in link %d is for %s, not %s", p.LinkID, ref, o.Ref)
	}
	return Notice{Kind: it.Kind, To: o, SignInURL: c.BaseURL + "/signin/" + tok,
		LinkExpires: now.Add(auth.LinkLife).In(lineup.Zone)}, nil
}

func (c Composer) composeRecoveryUsed(it outbox.Item, o person.Person, p Payload) (Notice, error) {
	return Notice{Kind: it.Kind, To: o, RecoveryLeft: p.Left, SignInURL: c.BaseURL + "/me"}, nil
}

// LinkWhen is when a sign-in link stops working, such as "3:15 pm".
func (n Notice) LinkWhen() string { return n.LinkExpires.Format("3:04 pm") }
