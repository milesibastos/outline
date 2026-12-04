package testutil

import (
	"slices"
	"sync"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/events"
)

// Events is an event publisher (events.Publisher) that records the events
// published.
type Events struct {
	mu     sync.Mutex
	events []events.Event
}

// Publish records the event.
func (p *Events) Publish(_ core.App, e events.Event) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.events = append(p.events, e)
	return nil
}

// All returns the events published, in order.
func (p *Events) All() []events.Event {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.events)
}

// Has reports whether an event with the name was published.
func (p *Events) Has(name string) bool {
	return slices.ContainsFunc(p.All(), func(e events.Event) bool { return e.Name == name })
}

// Named returns the events published as name, in order.
func (p *Events) Named(name string) []events.Event {
	var out []events.Event
	for _, e := range p.All() {
		if e.Name == name {
			out = append(out, e)
		}
	}
	return out
}
