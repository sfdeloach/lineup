package roster

import (
	"context"
	"fmt"
)

// Teams are the two deacon teams, each with its own base roster.
var Teams = []string{"A", "B"}

// SetHome sets an RE's permanent home position (OFF-5). The database
// refuses anyone but an active RE, a non-morning position, or a position
// a deacon holds in a base roster.
func SetHome(ctx context.Context, q Querier, officerID int64, positionCode string) error {
	_, err := q.ExecContext(ctx, `
		INSERT INTO re_home_positions (officer_id, position_id)
		SELECT ?, id FROM positions WHERE code = ?
		ON CONFLICT (officer_id) DO UPDATE SET position_id = excluded.position_id`,
		officerID, positionCode)
	if err != nil {
		return fmt.Errorf("set home %s: %w", positionCode, err)
	}
	return nil
}

// SetSlot puts a deacon in a position on one base-roster service list
// (OFF-5). The database refuses anyone but an active deacon, an RE home
// position, or the same man twice on one list.
func SetSlot(ctx context.Context, q Querier, team string, serviceNo int, positionCode string, officerID int64) error {
	_, err := q.ExecContext(ctx, `
		INSERT INTO base_roster_slots (team, service_no, position_id, officer_id)
		SELECT ?, ?, id, ? FROM positions WHERE code = ?
		ON CONFLICT (team, service_no, position_id) DO UPDATE SET officer_id = excluded.officer_id`,
		team, serviceNo, officerID, positionCode)
	if err != nil {
		return fmt.Errorf("set team %s service %d %s: %w", team, serviceNo, positionCode, err)
	}
	return nil
}

// ClearSlot leaves a base-roster position vacant.
func ClearSlot(ctx context.Context, q Querier, team string, serviceNo int, positionCode string) error {
	_, err := q.ExecContext(ctx, `
		DELETE FROM base_roster_slots
		WHERE team = ? AND service_no = ? AND position_id = (SELECT id FROM positions WHERE code = ?)`,
		team, serviceNo, positionCode)
	return err
}

// Entry is one position on a base-roster service list.
type Entry struct {
	Position  Position
	OfficerID int64 // 0 when vacant
	Name      string
	Home      bool // filled by the RE's home position
}

// List returns the base roster for one team and service list, one entry
// per morning position, in display order. Inactive officers are shown as
// vacant (OFF-2).
func List(ctx context.Context, q Querier, team string, serviceNo int) ([]Entry, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT p.id, p.format, p.code, p.side, p.number, p.bread, p.wine,
		       coalesce(o.id, 0), coalesce(o.name, ''), h.officer_id IS NOT NULL
		FROM positions p
		LEFT JOIN re_home_positions h ON h.position_id = p.id
		LEFT JOIN base_roster_slots s
		       ON s.position_id = p.id AND s.team = ? AND s.service_no = ?
		LEFT JOIN officers o
		       ON o.id = coalesce(h.officer_id, s.officer_id)
		      AND o.active = 1 AND o.office IN ('RE', 'DEACON')
		WHERE p.format = 'morning'
		ORDER BY p.sort`, team, serviceNo)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var es []Entry
	for rows.Next() {
		var e Entry
		p := &e.Position
		if err := rows.Scan(&p.ID, &p.Format, &p.Code, &p.Side, &p.Number, &p.Bread, &p.Wine,
			&e.OfficerID, &e.Name, &e.Home); err != nil {
			return nil, err
		}
		if e.OfficerID == 0 {
			e.Home = false
		}
		es = append(es, e)
	}
	return es, rows.Err()
}
