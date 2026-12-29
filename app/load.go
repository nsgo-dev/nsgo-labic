package main

import (
	"context"
	"encoding/json"
	"log"
	"time"

	"github.com/nsgo-dev/nsgo/core"
)

// owner is the part of the app that asked for some work off the app's goroutine. The work ends with it.
type owner struct {
	cx  *core.Scope
	ctx context.Context
}

// ownerOf makes cx an owner. Call it while cx builds, not in an event handler, whose own scope may go before the work ends.
func ownerOf(cx *core.Scope) owner { return owner{cx: cx, ctx: cx.Context()} }

// run does work off the app's goroutine and hands the outcome to done on it, unless the owner is gone.
func run[T any](o owner, work func(context.Context) (T, error), done func(T, error)) {
	go func() {
		v, err := work(o.ctx)
		o.cx.Post(func() { done(v, err) })
	}()
}

// loaded is something the server answered with, and how the last request for it went.
type loaded[T any] struct {
	value T
	// known says that value holds an answer, which may be older than err.
	known   bool
	at      time.Time
	loading bool
	err     error
}

// remote is a value of the server that the app shows and loads again.
type remote[T any] struct {
	owner
	a       *app
	s       *session
	state   *core.Signal[loaded[T]]
	request int
	// merge, when set, puts an answer together with the value before it.
	merge func(before, answer T) T
}

func newRemote[T any](cx *core.Scope, a *app, s *session) *remote[T] {
	return &remote[T]{owner: ownerOf(cx), a: a, s: s, state: core.NewSignalFunc(cx, loaded[T]{}, func(_, _ loaded[T]) bool { return false })}
}

func (r *remote[T]) get() loaded[T] { return r.state.Get() }
func (r *remote[T]) now() loaded[T] { return r.state.GetUntracked() }

// load asks for the value again. Only the newest request counts. then, which may be nil, runs after a good answer.
func (r *remote[T]) load(fetch func(context.Context) (T, error), then func(T)) {
	r.request++
	request := r.request
	r.state.Update(func(l loaded[T]) loaded[T] { l.loading = true; return l })
	run(r.owner, fetch, func(v T, err error) {
		if request != r.request || r.a.heard(r.s, err) {
			return
		}
		if err != nil {
			r.state.Update(func(l loaded[T]) loaded[T] { l.loading, l.err = false, err; return l })
			return
		}
		if r.merge != nil {
			v = r.merge(r.now().value, v)
		}
		r.put(v, r.cx.WallTime())
		if then != nil {
			then(v)
		}
	})
}

// put sets the value as an answer that arrived at a time. A request still on its way asked before that, so its answer no longer counts.
func (r *remote[T]) put(v T, at time.Time) {
	r.request++
	r.state.Set(loaded[T]{value: v, known: true, at: at})
}

// reset forgets the value and any request on its way.
func (r *remote[T]) reset() {
	r.request++
	r.state.Set(loaded[T]{})
}

// saved is a value kept on the device to show while the server has not answered yet.
type saved[T any] struct {
	At    time.Time `json:"at"`
	Value T         `json:"value"`
}

// recall shows what the last run saved under a key, if anything.
func (r *remote[T]) recall(key string) {
	if r.s.demo {
		return
	}
	text := core.Untracked(r.cx, func() string { text, _ := r.cx.Storage().GetItem(cachePrefix + key); return text })
	var v saved[T]
	if text == "" || json.Unmarshal([]byte(text), &v) != nil {
		return
	}
	r.put(v.Value, v.At)
}

// save keeps v under a key for recall.
func (r *remote[T]) save(key string, v T) {
	if r.s.demo {
		return
	}
	text, err := json.Marshal(saved[T]{At: r.cx.WallTime(), Value: v})
	if err != nil {
		log.Print("save ", key, ": ", err)
		return
	}
	keep(r.cx, cachePrefix+key, string(text))
}

// every runs fn again and again while active holds and the app is in front.
func every(cx *core.Scope, d time.Duration, active func() bool, fn func()) {
	on := core.NewMemo(cx, func() bool { return active() && cx.Env().Lifecycle() == core.LifecycleActive })
	cx.Effect(func() {
		if !on.Get() {
			return
		}
		var tick func()
		tick = func() {
			fn()
			cx.AfterFunc(d, tick)
		}
		cx.AfterFunc(d, tick)
	})
}
