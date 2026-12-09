// Package outbox queues and delivers every outgoing message (NOT-13).
//
// A queued item names a notice (kind and payload) and one recipient. At
// send time a Renderer turns it into a Message for its channel, and a
// Sender for that channel delivers it. The notice logic never knows the
// channel; adding texting later means a second Sender and templates.
package outbox

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/mail"
	"time"

	"github.com/sfdeloach/lineup/internal/person"
)

// Channels.
const Email = "email"

// Statuses.
const (
	Queued  = "queued"
	Sending = "sending"
	Sent    = "sent"
	Failed  = "failed"
	Skipped = "skipped"
)

const stamp = "2006-01-02T15:04:05Z"

// Item is one queued notice for one recipient.
type Item struct {
	ID                int64
	SendKey           string
	Channel           string
	Kind              string
	To                person.Ref // the one recipient (NOT-6): an officer or a staff member
	Payload           json.RawMessage
	Status            string
	Attempts          int
	LastError         string
	ProviderMessageID string
	// Report is what SES reported after sending (NOT-9): "bounce",
	// "soft-bounce" or "complaint"; empty when nothing was reported.
	Report string
}

// Message is a rendered email for exactly one recipient (NOT-6).
type Message struct {
	To          mail.Address
	Subject     string
	Text        string
	HTML        string
	Attachments []Attachment // files sent with it, such as the fallback packet's (NFR-13)
}

// Attachment is a file sent with a message. It is built at send time
// and never stored in the outbox.
type Attachment struct {
	Name string // the file name, such as "officers.csv"
	Type string // its media type, such as "text/csv; charset=utf-8"
	Data []byte
}

// ErrSkip, returned by a Renderer, means the notice no longer applies
// (the position was released, the service cancelled, the officer
// deactivated) and must not be sent (NOT-8, NFR-7).
var ErrSkip = errors.New("outbox: notice no longer applies")

// ErrStopped, returned by a Renderer, means email to the recipient is
// stopped after a bounce or a spam complaint (NOT-9). The item fails
// without being sent, and is alerted like any failure.
var ErrStopped = errors.New("outbox: email to this person is stopped")

// Renderer renders a queued item at send time, inside the transaction
// that marks it as sending, so anything it issues (such as link tokens)
// is committed only with that mark.
type Renderer interface {
	Render(ctx context.Context, tx *sql.Tx, it Item) (Message, error)
}

// Sender delivers a message and returns the provider's message ID.
type Sender interface {
	Send(ctx context.Context, m Message) (string, error)
}

// Querier is satisfied by *sql.DB and *sql.Tx.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Enqueue queues an item to send now. An item whose send key is already
// in the outbox is ignored and Enqueue returns false (NFR-7).
func Enqueue(ctx context.Context, q Querier, it Item, now time.Time) (bool, error) {
	if it.SendKey == "" || it.Kind == "" || !it.To.Valid() {
		return false, errors.New("outbox: send key, kind and recipient are required")
	}
	var officerID, staffID any
	if it.To.Kind == person.Officer {
		officerID = it.To.ID
	} else {
		staffID = it.To.ID
	}
	if it.Channel == "" {
		it.Channel = Email
	}
	payload := string(it.Payload)
	if payload == "" {
		payload = "{}"
	}
	res, err := q.ExecContext(ctx, `
		INSERT INTO outbox (send_key, channel, kind, officer_id, staff_id, payload, next_attempt_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (send_key) DO NOTHING`,
		it.SendKey, it.Channel, it.Kind, officerID, staffID, payload, now.UTC().Format(stamp))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

const itemCols = `SELECT id, send_key, channel, kind, coalesce(officer_id, 0), coalesce(staff_id, 0),
	payload, status, attempts,
	coalesce(last_error, ''), coalesce(provider_message_id, ''), coalesce(report, '') FROM outbox`

func scanItem(s interface{ Scan(...any) error }) (Item, error) {
	var it Item
	var payload string
	var officerID, staffID int64
	err := s.Scan(&it.ID, &it.SendKey, &it.Channel, &it.Kind, &officerID, &staffID, &payload,
		&it.Status, &it.Attempts, &it.LastError, &it.ProviderMessageID, &it.Report)
	it.Payload = json.RawMessage(payload)
	if officerID != 0 {
		it.To = person.OfficerRef(officerID)
	} else {
		it.To = person.StaffRef(staffID)
	}
	return it, err
}

// List returns every outbox item, oldest first.
func List(ctx context.Context, q Querier) ([]Item, error) {
	rows, err := q.QueryContext(ctx, itemCols+` ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var its []Item
	for rows.Next() {
		it, err := scanItem(rows)
		if err != nil {
			return nil, err
		}
		its = append(its, it)
	}
	return its, rows.Err()
}

// Unalerted returns the items that didn't reach their recipient and
// that no alert has named yet, oldest first (NOT-9): those that failed
// for good, and those sent that SES later reported as bounced or marked
// as spam.
func Unalerted(ctx context.Context, q Querier) ([]Item, error) {
	rows, err := q.QueryContext(ctx, itemCols+`
		WHERE (status = 'failed' OR (status = 'sent' AND report IS NOT NULL)) AND alerted_at IS NULL ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var its []Item
	for rows.Next() {
		it, err := scanItem(rows)
		if err != nil {
			return nil, err
		}
		its = append(its, it)
	}
	return its, rows.Err()
}

// MarkAlerted records that an alert names these items.
func MarkAlerted(ctx context.Context, q Querier, ids []int64, now time.Time) error {
	for _, id := range ids {
		if _, err := q.ExecContext(ctx, `UPDATE outbox SET alerted_at = ? WHERE id = ?`,
			now.UTC().Format(stamp), id); err != nil {
			return err
		}
	}
	return nil
}
