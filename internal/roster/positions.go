// Package roster holds serving positions and the base rosters that
// morning lineups are generated from.
package roster

import (
	"context"
	"database/sql"
	"fmt"
)

// Position is one serving position, such as L3 (Lakeside 3).
type Position struct {
	ID     int64
	Format string // "morning" or "evening"
	Code   string // "L1" … "W10", or "LT" … "WC" in the evening
	Side   string // "L" (Lakeside) or "W" (Wayside)
	Number int    // 1–10 for morning positions; 0 for evening ones
	Spot   string // "transept", "side" or "center" for evening positions
	Bread  int    // bread trays (GEN-8); 0 for evening positions
	Wine   int    // wine trays (GEN-8); 0 for evening positions
}

// Name is how the position is written for people: "Lakeside 3" for a
// morning position, "Lakeside transept" for an evening one.
func (p Position) Name() string {
	if p.Spot != "" {
		return p.SideName() + " " + p.Spot
	}
	return fmt.Sprintf("%s %d", p.SideName(), p.Number)
}

// HasTrays reports whether the position has fixed tray counts (morning).
func (p Position) HasTrays() bool { return p.Bread+p.Wine > 0 }

// SideName is the spelled-out side, "Lakeside" or "Wayside".
func (p Position) SideName() string {
	if p.Side == "L" {
		return "Lakeside"
	}
	return "Wayside"
}

// Positions returns every position of the given format in display order.
func Positions(ctx context.Context, q Querier, format string) ([]Position, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT id, format, code, side, coalesce(number, 0), coalesce(spot, ''), bread, wine
		FROM positions WHERE format = ? ORDER BY sort`, format)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ps []Position
	for rows.Next() {
		var p Position
		if err := rows.Scan(&p.ID, &p.Format, &p.Code, &p.Side, &p.Number, &p.Spot, &p.Bread, &p.Wine); err != nil {
			return nil, err
		}
		ps = append(ps, p)
	}
	return ps, rows.Err()
}

// PositionByCode looks up one position by its code, such as "W7".
func PositionByCode(ctx context.Context, q Querier, code string) (Position, error) {
	var p Position
	err := q.QueryRowContext(ctx, `
		SELECT id, format, code, side, coalesce(number, 0), coalesce(spot, ''), bread, wine
		FROM positions WHERE code = ?`, code).
		Scan(&p.ID, &p.Format, &p.Code, &p.Side, &p.Number, &p.Spot, &p.Bread, &p.Wine)
	if err == sql.ErrNoRows {
		return p, fmt.Errorf("no position %q", code)
	}
	return p, err
}

// Querier is satisfied by *sql.DB and *sql.Tx.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}
