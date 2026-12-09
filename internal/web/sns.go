package web

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/sfdeloach/lineup/internal/bounce"
)

// routeProvider: posted by an outside service, which proves itself by
// signing each message; no session and no form token.
const routeProvider routeKind = "provider"

// maxSNSBody bounds a post from SNS. SES reports are a few kilobytes.
const maxSNSBody = 256 << 10

func (s *Server) snsRoutes(mux *http.ServeMux) {
	s.routes = append(s.routes, route{"POST /sns/ses", routeProvider})
	mux.HandleFunc("POST /sns/ses", s.sesReport)
}

// sesReport takes in Amazon SES's bounce and complaint reports, posted
// by SNS (NOT-9). Only a message SNS signed for the configured topic,
// less than an hour old, is acted on (bounce.Verifier). A subscription
// confirmation is accepted by opening its link. A report is recorded on
// the message it names, and the next sweep raises the alert.
//
// It answers 204 once a message is handled, including a report that
// matches nothing (a retry wouldn't help), 400 when a post is refused,
// and 5xx when SNS should try again. Nothing it logs holds an address.
func (s *Server) sesReport(w http.ResponseWriter, r *http.Request) {
	if s.Bounces == nil {
		http.NotFound(w, r)
		return
	}
	log := s.log()
	refuse := func(reason string) {
		log.Warn("sns: post refused", "reason", reason)
		http.Error(w, "Bad request", http.StatusBadRequest)
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxSNSBody))
	if err != nil {
		refuse("size")
		return
	}
	var e bounce.Envelope
	if err := json.Unmarshal(body, &e); err != nil {
		refuse("json")
		return
	}
	ctx := r.Context()
	if err := s.Bounces.Verify(ctx, e); err != nil {
		if rej, ok := errors.AsType[*bounce.Rejected](err); ok {
			refuse(rej.Reason)
			return
		}
		log.Error("sns: could not check a post", "err", err)
		http.Error(w, "Try again", http.StatusServiceUnavailable)
		return
	}

	switch e.Type {
	case bounce.SubscriptionConfirmation:
		if err := s.Bounces.Confirm(ctx, e); err != nil {
			log.Error("sns: subscription not confirmed", "err", err)
			http.Error(w, "Try again", http.StatusBadGateway)
			return
		}
		log.Info("sns: subscription confirmed")
	case bounce.UnsubscribeConfirmation:
		log.Warn("sns: unsubscribed from the topic; bounce reports have stopped")
	case bounce.Notification:
		rep, err := bounce.Parse(e.Message)
		if errors.Is(err, bounce.ErrIgnored) {
			log.Info("sns: not a bounce or complaint; ignored")
			break
		}
		if err != nil {
			log.Warn("sns: unreadable report", "err", err)
			break
		}
		res, err := bounce.Apply(ctx, s.DB, rep, s.now())
		if err != nil {
			log.Error("sns: report not recorded", "err", err)
			http.Error(w, "Try again", http.StatusInternalServerError)
			return
		}
		if !res.Matched {
			log.Warn("sns: report matched no message", "report", rep.Kind, "subtype", rep.SubType)
			break
		}
		log.Info("sns: report recorded", "report", rep.Kind, "subtype", rep.SubType, "id", res.OutboxID,
			"to", res.To.String(), "repeat", !res.Applied, "email_stopped", res.Stopped)
	}
	w.WriteHeader(http.StatusNoContent)
}
