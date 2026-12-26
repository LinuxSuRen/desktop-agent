// Package camera shares local FFmpeg camera captures among subscribers.
package camera

import (
	"context"
	"errors"
	"sync"
)

// ErrNotFound indicates that the requested ID isn't in the camera list.
var ErrNotFound = errors.New("camera not found")

var cameras = registry{list: enumerate, start: startFFmpeg, active: make(map[string]*capture)}

// Subscribe delivers immutable JPEGs. Cancel ctx when finished. A closed
// channel without cancellation means that the device stream ended.
func Subscribe(ctx context.Context, id string) (<-chan []byte, error) {
	return cameras.subscribe(ctx, id)
}

type pump func(publish func([]byte))
type registry struct {
	list   func(context.Context) (map[string]string, error)
	start  func(context.Context, string) (pump, error)
	mu     sync.Mutex
	active map[string]*capture
}

type capture struct {
	stop context.CancelFunc
	done chan struct{}
	subs map[chan []byte]struct{}
}

func (r *registry) subscribe(ctx context.Context, id string) (<-chan []byte, error) {
	if id == "" {
		return nil, ErrNotFound
	}
	for {
		var selector string
		r.mu.Lock()
		c := r.active[id]
		if c == nil {
			r.mu.Unlock()
			ids, err := r.list(ctx)
			if err != nil {
				return nil, err
			}
			// Never pass a client-supplied path or FFmpeg input expression through.
			selector = ids[id]
			if selector == "" {
				return nil, ErrNotFound
			}
			r.mu.Lock()
			c = r.active[id]
		}
		if err := ctx.Err(); err != nil {
			r.mu.Unlock()
			return nil, err
		}
		if c == nil {
			lifetime, cancel := context.WithCancel(context.Background())
			run, err := r.start(lifetime, selector)
			if err != nil {
				cancel()
				r.mu.Unlock()
				return nil, err
			}
			c = &capture{stop: cancel, done: make(chan struct{}), subs: make(map[chan []byte]struct{})}
			r.active[id] = c
			go r.run(id, c, run)
		} else if len(c.subs) == 0 {
			// Last subscriber left. Don't reopen an exclusive device before Wait.
			r.mu.Unlock()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-c.done:
				continue
			}
		}
		ch := make(chan []byte, 1)
		c.subs[ch] = struct{}{}
		r.mu.Unlock()
		go r.unsubscribe(ctx, c, ch)
		return ch, nil
	}
}

func (r *registry) unsubscribe(ctx context.Context, c *capture, ch chan []byte) {
	select {
	case <-c.done:
		return
	case <-ctx.Done():
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := c.subs[ch]; ok {
		delete(c.subs, ch)
		close(ch)
		if len(c.subs) == 0 {
			c.stop()
		}
	}
}

func (r *registry) run(id string, c *capture, run pump) {
	run(func(frame []byte) {
		r.mu.Lock()
		defer r.mu.Unlock()
		for ch := range c.subs {
			// Only this producer sends. Discard any stale frame before publishing.
			select {
			case <-ch:
			default:
			}
			ch <- frame
		}
	})
	r.mu.Lock()
	defer r.mu.Unlock()
	c.stop()
	for ch := range c.subs {
		close(ch)
	}
	clear(c.subs)
	delete(r.active, id)
	close(c.done)
}
