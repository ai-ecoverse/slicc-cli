package main

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/ctl"
)

type reviewNotice struct {
	once    sync.Once
	printed chan struct{}
}

func (n *reviewNotice) Write(b []byte) (int, error) {
	n.once.Do(func() { close(n.printed) })
	return len(b), nil
}
func TestDeskAcceptedAtCancellation(t *testing.T) {
	for range 64 {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		notice := &reviewNotice{printed: make(chan struct{})}
		desk := &listenerDesk{quiet: true, out: notice}
		applied, release := make(chan struct{}), make(chan struct{})
		answered := make(chan error, 1)
		go func() {
			word, e := desk.ask(ctx, listenerCard{Kind: "lease"}, func(string) (string, error) { close(applied); <-release; return "issued", nil })
			if e == nil && word != "approve" {
				e = errors.New("lost decision")
			}
			answered <- e
		}()
		<-notice.printed
		card := desk.show(ctl.Request{})["review"].(listenerCard)
		reply := make(chan map[string]any, 1)
		go func() { reply <- desk.decide(ctl.Request{Request: card.Ticket, Decision: "approve"}) }()
		<-applied
		cancel()
		close(release)
		r := <-reply
		if r["ok"] != true || r["lease"] != "issued" {
			t.Fatalf("reviewer reply: %+v", r)
		}
		if e := <-answered; e != nil {
			t.Fatalf("listener discarded the accepted decision: %v", e)
		}
	}
}
