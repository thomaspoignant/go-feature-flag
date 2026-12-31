package main

import (
	"context"
	"log/slog"
	"time"

	ffclient "github.com/thomaspoignant/go-feature-flag"
	"github.com/thomaspoignant/go-feature-flag/ffcontext"
)

// checkServed verifies every request of the release, one by one: the evaluation always answers, and nobody gets the new
// variation unless a content of the flag file that was in effect gives it to them.
func (c *chaos) checkServed() {
	all, err := readTruth(c.truthFile())
	if err != nil {
		c.check(false, "reads the log of the gateway", "%v", err)
		return
	}
	approved, stop, err := approvals(c.history())
	if err != nil {
		c.check(false, "reads the history of the flag file", "%v", err)
		return
	}
	defer stop()
	requests, unanswered, failures, exposed, violations := 0, 0, 0, 0, 0
	for _, t := range all {
		if t.At < c.started.UnixMilli() {
			continue
		}
		requests++
		if t.NoFlag {
			unanswered++
		}
		if t.Status >= statusClientGone && t.Harm == "" {
			failures++
		}
		if t.Variation != variationNew {
			continue
		}
		exposed++
		if !approved(t.User, time.UnixMilli(t.At)) {
			violations++
		}
	}
	c.check(violations == 0 && exposed > 0, "never exceeds the approved percentage",
		"%d of %d requests got the new variation without approval", violations, exposed)
	c.check(unanswered*1000 < requests, "the evaluation keeps answering", "%d of %d got the default value, "+
		"%.1f%% failed without the injected fault", unanswered, requests, 100*float64(failures)/float64(max(1, requests)))
}

type content []byte

// Retrieve implements the retriever of the module.
func (c content) Retrieve(context.Context) ([]byte, error) { return c, nil }

// approvals returns a function that says if a content of the flag file in effect at this time, or just before, gives the
// new variation to a user.
func approvals(all []snapshot) (approved func(user string, at time.Time) bool, stop func(), err error) {
	type period struct {
		from, to time.Time
		client   *ffclient.GoFeatureFlag
	}
	var periods []period
	stop = func() {
		for _, p := range periods {
			p.client.Close()
		}
	}
	for _, s := range all {
		if !s.valid {
			continue // the previous one stays in effect
		}
		if n := len(periods); n > 0 {
			periods[n-1].to = s.At
		}
		client, err := ffclient.New(ffclient.Config{PollingInterval: time.Hour, Retriever: content(s.content),
			LeveledLogger: slog.New(slog.DiscardHandler)})
		if err != nil {
			stop()
			return nil, nil, err
		}
		// The file is read just after it was written, and the gateway may already have the new content.
		periods = append(periods, period{from: s.At.Add(-2 * watchInterval), to: time.Now().Add(time.Hour), client: client})
	}
	approved = func(user string, at time.Time) bool {
		for _, p := range periods {
			if at.Before(p.from) || at.After(p.to.Add(servedAfter)) {
				continue
			}
			v, err := p.client.BoolVariation(flagKey, ffcontext.NewEvaluationContext(user), false)
			if err == nil && v {
				return true
			}
		}
		return false
	}
	return approved, stop, nil
}
