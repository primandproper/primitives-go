package eventstream

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"pgregory.net/rapid"
)

// loggingStream records every Send and Close it is given. A stream with a
// sendErr or closeErr fails that call every time, with an error no other stream
// returns, so that a joined error can be read back to the streams behind it.
type loggingStream struct {
	sendErr  error
	closeErr error
	done     chan struct{}
	// received holds the Type of every event Send was given, whether or not it
	// then failed: a failing stream still has to be tried, and only once.
	received []string
	id       int
	closes   int
	mu       sync.Mutex
}

var _ EventStream = (*loggingStream)(nil)

func newLoggingStream(id int, sendFails, closeFails bool) *loggingStream {
	s := &loggingStream{id: id, done: make(chan struct{})}
	if sendFails {
		s.sendErr = fmt.Errorf("stream %d: send failed", id)
	}

	if closeFails {
		s.closeErr = fmt.Errorf("stream %d: close failed", id)
	}

	return s
}

func (s *loggingStream) Send(_ context.Context, event *Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.received = append(s.received, event.Type)

	return s.sendErr
}

func (s *loggingStream) Done() <-chan struct{} { return s.done }

func (s *loggingStream) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.closes++
	if s.closes == 1 {
		close(s.done)
	}

	return s.closeErr
}

func streamIDs(streams []*loggingStream) []int {
	ids := make([]int, 0, len(streams))
	for _, s := range streams {
		ids = append(ids, s.id)
	}

	return ids
}

// Groups and members share one small alphabet, so that operations collide and
// so that a mix-up between a group and a member of the same name would show.
var streamNames = []string{"", "a", "b"}

// The generators here are functions rather than package variables because the
// two properties run in parallel, and a rapid.Generator nested in another is
// written to the first time it is drawn from.
func streamNameGen() *rapid.Generator[string] { return rapid.SampledFrom(streamNames) }

// memberSetGen is the set of members a filtered broadcast includes.
func memberSetGen() *rapid.Generator[[]string] {
	return rapid.SliceOfNDistinct(streamNameGen(), 0, len(streamNames), rapid.ID)
}

// modelStream is one Add, and what its stream should have seen since. Entries
// are kept after deregistration, to check that nothing reaches them again.
type modelStream struct {
	stream     *loggingStream
	deregister func(context.Context)
	group      string
	member     string
	received   []string
	closes     int
	registered bool
}

// managerMachine drives the StreamManager and a flat list of registrations with
// the same operations, and fails as soon as they disagree.
type managerMachine struct {
	sut       *StreamManager[*loggingStream]
	added     []*modelStream
	published int
}

// registered lists the registrations in a group that include accepts, oldest first.
func (m *managerMachine) registered(group string, include func(member string) bool) []*modelStream {
	var out []*modelStream

	for _, s := range m.added {
		if s.registered && s.group == group && include(s.member) {
			out = append(out, s)
		}
	}

	return out
}

func everyMember(string) bool { return true }

func only(member string) func(string) bool {
	return func(m string) bool { return m == member }
}

func (m *managerMachine) nextEvent() *Event {
	m.published++

	return &Event{Type: fmt.Sprintf("event %d", m.published)}
}

// expectDelivery records event against targets and checks that err reports the
// failures of those targets and of no other stream.
func (m *managerMachine) expectDelivery(t *rapid.T, targets []*modelStream, event *Event, err error) {
	anyFailed := false

	for _, s := range targets {
		s.received = append(s.received, event.Type)
		anyFailed = anyFailed || s.stream.sendErr != nil
	}

	must.EqOp(t, anyFailed, err != nil)

	for _, s := range m.added {
		if s.stream.sendErr != nil {
			must.EqOp(t, slices.Contains(targets, s), errors.Is(err, s.stream.sendErr),
				must.Sprintf("whether stream %d is in the reported failures", s.stream.id))
		}
	}
}

func (m *managerMachine) Add(t *rapid.T) {
	s := &modelStream{
		group:      streamNameGen().Draw(t, "group"),
		member:     streamNameGen().Draw(t, "member"),
		stream:     newLoggingStream(len(m.added), rapid.Bool().Draw(t, "sendFails"), rapid.Bool().Draw(t, "closeFails")),
		registered: true,
	}

	s.deregister = m.sut.Add(t.Context(), s.group, s.member, s.stream)
	m.added = append(m.added, s)
}

// Deregister draws from every registration there has been, so it also covers
// deregistering twice and deregistering after CloseAll.
func (m *managerMachine) Deregister(t *rapid.T) {
	if len(m.added) == 0 {
		t.Skip("no stream has been added yet")
	}

	s := m.added[rapid.IntRange(0, len(m.added)-1).Draw(t, "stream")]

	s.deregister(t.Context())
	s.registered = false
}

func (m *managerMachine) CloseAll(t *rapid.T) {
	err := m.sut.CloseAll(t.Context())

	anyFailed := false

	for _, s := range m.added {
		if s.stream.closeErr != nil {
			anyFailed = anyFailed || s.registered
			must.EqOp(t, s.registered, errors.Is(err, s.stream.closeErr),
				must.Sprintf("whether stream %d is in the reported failures", s.stream.id))
		}

		if s.registered {
			s.closes++
			s.registered = false
		}
	}

	must.EqOp(t, anyFailed, err != nil)
}

func (m *managerMachine) BroadcastToGroup(t *rapid.T) {
	group := streamNameGen().Draw(t, "group")
	event := m.nextEvent()

	err := m.sut.BroadcastToGroup(t.Context(), group, event)

	m.expectDelivery(t, m.registered(group, everyMember), event, err)
}

func (m *managerMachine) BroadcastToGroupFiltered(t *rapid.T) {
	group := streamNameGen().Draw(t, "group")
	included := memberSetGen().Draw(t, "included")
	event := m.nextEvent()

	var asked []string

	err := m.sut.BroadcastToGroupFiltered(t.Context(), group, event, func(member string) bool {
		asked = append(asked, member)

		return slices.Contains(included, member)
	})

	m.expectDelivery(t, m.registered(group, func(member string) bool { return slices.Contains(included, member) }), event, err)

	// The filter is asked once per member, however many streams the member holds.
	members := map[string]bool{}
	for _, s := range m.registered(group, everyMember) {
		members[s.member] = true
	}

	slices.Sort(asked)
	must.SliceEqOp(t, slices.Sorted(maps.Keys(members)), asked)
}

func (m *managerMachine) SendToMember(t *rapid.T) {
	group := streamNameGen().Draw(t, "group")
	member := streamNameGen().Draw(t, "member")
	event := m.nextEvent()

	err := m.sut.SendToMember(t.Context(), group, member, event)

	targets := m.registered(group, only(member))
	if len(targets) == 0 {
		must.ErrorIs(t, err, ErrNoSuchMember)

		return
	}

	must.False(t, errors.Is(err, ErrNoSuchMember))
	m.expectDelivery(t, targets, event, err)
}

// Check compares every stream's log and every read method with the model after
// every operation.
func (m *managerMachine) Check(t *rapid.T) {
	ctx := t.Context()

	for _, s := range m.added {
		must.SliceEqOp(t, s.received, s.stream.received, must.Sprintf("events sent to stream %d", s.stream.id))
		must.EqOp(t, s.closes, s.stream.closes, must.Sprintf("times stream %d was closed", s.stream.id))
	}

	ids := func(registrations []*modelStream) []int {
		out := make([]int, 0, len(registrations))
		for _, s := range registrations {
			out = append(out, s.stream.id)
		}

		return out
	}

	for _, group := range streamNames {
		want := ids(m.registered(group, everyMember))

		must.EqOp(t, len(want) > 0, m.sut.GroupHasStreams(ctx, group))
		must.EqOp(t, len(want), m.sut.GetStreamCount(ctx, group))

		// A group's streams come back in no promised order. IDs are handed out
		// in order, so want is already sorted.
		got := streamIDs(m.sut.GetGroupStreams(ctx, group))
		slices.Sort(got)
		must.SliceEqOp(t, want, got)

		// A member's come back oldest first.
		for _, member := range streamNames {
			must.SliceEqOp(t, ids(m.registered(group, only(member))), streamIDs(m.sut.GetMemberStreams(ctx, group, member)))
		}
	}
}

// TestProperty_StreamManager_MatchesModel runs random sequences of adds,
// deregistrations, CloseAlls and publishes, over streams some of which fail,
// against a flat list of registrations.
func TestProperty_StreamManager_MatchesModel(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		t.Repeat(rapid.StateMachineActions(&managerMachine{sut: NewStreamManager[*loggingStream]()}))
	})
}

type streamOp int

const (
	opAdd streamOp = iota
	opDeregister
	opCloseAll
	opBroadcast
	opBroadcastFiltered
	opSendToMember
	opRead
)

// streamStep is one operation of a worker's script, drawn before any worker
// starts because a rapid.T may not be drawn from concurrently.
type streamStep struct {
	Group      string
	Member     string
	Included   []string
	Op         streamOp
	Stream     int
	SendFails  bool
	CloseFails bool
}

func streamStepGen() *rapid.Generator[streamStep] {
	return rapid.Custom(func(t *rapid.T) streamStep {
		return streamStep{
			// CloseAll is drawn less than the rest so that streams live long
			// enough to be published to.
			Op: rapid.SampledFrom([]streamOp{
				opAdd, opAdd, opAdd, opDeregister, opDeregister, opCloseAll,
				opBroadcast, opBroadcast, opBroadcastFiltered, opSendToMember, opRead,
			}).Draw(t, "op"),
			Group:      streamNameGen().Draw(t, "group"),
			Member:     streamNameGen().Draw(t, "member"),
			Included:   memberSetGen().Draw(t, "included"),
			Stream:     rapid.IntRange(0, 9).Draw(t, "stream"),
			SendFails:  rapid.Bool().Draw(t, "sendFails"),
			CloseFails: rapid.Bool().Draw(t, "closeFails"),
		}
	})
}

// span is when a call ran, in ticks of a counter shared by every worker: Start
// is taken before the call and End after it, so one span ending before another
// starts means the first call returned before the second was made.
type span struct{ start, end int64 }

func (s span) before(other span) bool { return s.end < other.start }

// trackedStream is one Add made by a worker. deregistered is its first
// deregistration; later ones must change nothing.
type trackedStream struct {
	stream       *loggingStream
	deregister   func(context.Context)
	deregistered *span
	group        string
	member       string
	added        span
}

// observation is a call that saw a group's streams: a publish, or a read.
type observation struct {
	err     error
	include func(member string) bool
	group   string
	event   string
	// seen lists the streams a read returned. It is nil for a publish, whose
	// streams are read out of their own logs by event.
	seen  []int
	span  span
	count int
	op    streamOp
}

// streamWorker runs one script and records what happened. It asserts nothing
// itself: a failed must has to run on the goroutine rapid called.
type streamWorker struct {
	sut       *StreamManager[*loggingStream]
	ticks     *atomic.Int64
	streams   []*trackedStream
	observed  []*observation
	closeAlls []span
	id        int
}

func (w *streamWorker) timed(call func()) span {
	start := w.ticks.Add(1)
	call()

	return span{start: start, end: w.ticks.Add(1)}
}

func (w *streamWorker) run(ctx context.Context, script []streamStep) {
	for i := range script {
		step := &script[i]
		o := &observation{op: step.Op, group: step.Group, include: everyMember, event: fmt.Sprintf("event %d/%d", w.id, i)}
		event := &Event{Type: o.event}

		switch step.Op {
		case opAdd:
			s := &trackedStream{
				group:  step.Group,
				member: step.Member,
				stream: newLoggingStream(w.id*1000+i, step.SendFails, step.CloseFails),
			}
			s.added = w.timed(func() { s.deregister = w.sut.Add(ctx, s.group, s.member, s.stream) })
			w.streams = append(w.streams, s)

			continue
		case opDeregister:
			if len(w.streams) == 0 {
				continue
			}

			s := w.streams[step.Stream%len(w.streams)]
			ran := w.timed(func() { s.deregister(ctx) })

			if s.deregistered == nil {
				s.deregistered = &ran
			}

			continue
		case opCloseAll:
			// Its error is checked against a model by MatchesModel; here only
			// which streams it closed matters.
			w.closeAlls = append(w.closeAlls, w.timed(func() { _ = w.sut.CloseAll(ctx) }))

			continue
		case opBroadcast:
			o.span = w.timed(func() { o.err = w.sut.BroadcastToGroup(ctx, step.Group, event) })
		case opBroadcastFiltered:
			o.include = func(member string) bool { return slices.Contains(step.Included, member) }
			o.span = w.timed(func() { o.err = w.sut.BroadcastToGroupFiltered(ctx, step.Group, event, o.include) })
		case opSendToMember:
			o.include = only(step.Member)
			o.span = w.timed(func() { o.err = w.sut.SendToMember(ctx, step.Group, step.Member, event) })
		case opRead:
			o.span = w.timed(func() {
				o.seen = streamIDs(w.sut.GetGroupStreams(ctx, step.Group))
				o.count = w.sut.GetStreamCount(ctx, step.Group)
			})

			// The member's read is an observation of its own.
			member := &observation{op: opRead, group: step.Group, include: only(step.Member)}
			member.span = w.timed(func() { member.seen = streamIDs(w.sut.GetMemberStreams(ctx, step.Group, step.Member)) })
			member.count = len(member.seen)
			w.observed = append(w.observed, member)
		}

		w.observed = append(w.observed, o)
	}
}

// presence says whether s was registered throughout a call, and whether it can
// have been registered at any point during it. Between the two, the calls
// overlapped and either answer is right.
func (s *trackedStream) presence(during span, closeAlls []span) (throughout, possibly bool) {
	throughout = s.added.before(during)
	possibly = !during.before(s.added)

	if s.deregistered != nil {
		throughout = throughout && during.before(*s.deregistered)
		possibly = possibly && !s.deregistered.before(during)
	}

	for _, c := range closeAlls {
		// A CloseAll that returned before the Add cannot have touched it, and
		// one that began after the Add returned must have.
		if !c.before(s.added) && !during.before(c) {
			throughout = false
		}

		if s.added.before(c) && c.before(during) {
			possibly = false
		}
	}

	return throughout, possibly
}

// checkObservation holds one publish or read to what every interleaving owes:
// each stream there throughout is seen once, each stream there at no point is
// not seen, none is seen twice, and a publish reports exactly the failures of
// the streams it reached.
func checkObservation(t *rapid.T, o *observation, streams []*trackedStream, closeAlls []span) {
	least, most, reached := 0, 0, 0
	anyFailed := false

	for _, s := range streams {
		var times int
		if o.op == opRead {
			times = countOf(o.seen, s.stream.id)
		} else {
			times = countOf(s.stream.received, o.event)
		}

		throughout, possibly := s.presence(o.span, closeAlls)
		addressed := s.group == o.group && o.include(s.member)

		if addressed && throughout {
			least++
		}

		if addressed && possibly {
			most++
		}

		switch {
		case addressed && throughout:
			must.EqOp(t, 1, times, must.Sprintf("stream %d was registered throughout", s.stream.id))
		case addressed && possibly:
			must.LessEq(t, 1, times, must.Sprintf("stream %d was seen more than once", s.stream.id))
		default:
			must.EqOp(t, 0, times, must.Sprintf("stream %d was not registered there", s.stream.id))
		}

		reached += times

		if s.stream.sendErr != nil && o.op != opRead {
			anyFailed = anyFailed || times > 0
			must.EqOp(t, times > 0, errors.Is(o.err, s.stream.sendErr))
		}
	}

	switch o.op {
	case opRead:
		must.Between(t, least, o.count, most)
	case opSendToMember:
		must.EqOp(t, reached == 0, errors.Is(o.err, ErrNoSuchMember))
		must.EqOp(t, anyFailed || reached == 0, o.err != nil)
	default:
		must.EqOp(t, anyFailed, o.err != nil)
	}
}

func countOf[E comparable](s []E, want E) int {
	n := 0

	for _, e := range s {
		if e == want {
			n++
		}
	}

	return n
}

// TestProperty_StreamManager_ConcurrentPublishesReachRegistered runs several
// scripts of operations at once against one manager, and checks each publish
// and read against the streams that were certainly, and possibly, registered
// while it ran.
func TestProperty_StreamManager_ConcurrentPublishesReachRegistered(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		scripts := rapid.SliceOfN(rapid.SliceOfN(streamStepGen(), 1, 30), 2, 6).Draw(t, "scripts")
		sut := NewStreamManager[*loggingStream]()

		workers := make([]*streamWorker, len(scripts))
		start := make(chan struct{})

		var (
			ticks atomic.Int64
			wg    sync.WaitGroup
		)

		for i, script := range scripts {
			w := &streamWorker{sut: sut, ticks: &ticks, id: i}
			workers[i] = w

			wg.Go(func() {
				<-start
				w.run(t.Context(), script)
			})
		}

		close(start)
		wg.Wait()

		var (
			streams   []*trackedStream
			closeAlls []span
		)

		for _, w := range workers {
			streams = append(streams, w.streams...)
			closeAlls = append(closeAlls, w.closeAlls...)
		}

		for _, w := range workers {
			for _, o := range w.observed {
				checkObservation(t, o, streams, closeAlls)
			}
		}

		// With everything finished there is one right answer again: a stream is
		// registered unless it was deregistered or a CloseAll took it, and a
		// CloseAll that took it closed it once.
		for _, group := range streamNames {
			var want []int

			for _, s := range streams {
				test.LessEq(t, 1, s.stream.closes)

				if s.group == group && s.deregistered == nil && s.stream.closes == 0 {
					want = append(want, s.stream.id)
				}
			}

			got := streamIDs(sut.GetGroupStreams(t.Context(), group))
			slices.Sort(want)
			slices.Sort(got)
			must.SliceEqOp(t, want, got)
		}
	})
}
