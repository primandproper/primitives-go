package eventstream

import (
	"context"
	"slices"
	"sync"

	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"
)

const (
	managerObservabilityName = "event_stream_manager"
)

// registration is one Add. Its address is the identity a deregistration compares,
// so two streams under one member are never mistaken for each other, whatever S is.
type registration[S EventStream] struct {
	stream S
}

// StreamManager manages active event streams grouped by group ID and member ID.
//
// A member may hold any number of streams at once: a second browser tab, a second
// device, or a reconnect that arrives before the old connection is known to be
// dead. Each is registered, sent to, and deregistered on its own.
type StreamManager[S EventStream] struct {
	o11y observability.Observer
	// streams is keyed by group ID, then member ID. A member's registrations are in
	// the order they were added, and neither level ever holds an empty entry.
	streams map[string]map[string][]*registration[S]
	mu      sync.RWMutex
}

// NewStreamManager creates a new StreamManager.
func NewStreamManager[S EventStream](opts ...Option) *StreamManager[S] {
	o := newOptions(opts)

	return &StreamManager[S]{
		o11y:    observability.NewObserver(managerObservabilityName, o.logger, o.tracerProvider),
		streams: make(map[string]map[string][]*registration[S]),
	}
}

// Add registers a stream for a group and member, alongside any the member already
// holds, and returns the function that deregisters it.
//
// The returned function removes this registration and no other, so a connection's
// cleanup cannot deregister the connection that replaced it. It does not close the
// stream. Calling it more than once, or after CloseAll, is harmless.
func (m *StreamManager[S]) Add(ctx context.Context, groupID, memberID string, stream S) (deregister func(context.Context)) {
	_, op := m.o11y.Begin(ctx,
		observability.WithValue("group_id", groupID),
		observability.WithValue("member_id", memberID),
	)
	defer op.End()

	reg := &registration[S]{stream: stream}

	m.mu.Lock()
	defer m.mu.Unlock()

	if m.streams[groupID] == nil {
		m.streams[groupID] = make(map[string][]*registration[S])
	}
	m.streams[groupID][memberID] = append(m.streams[groupID][memberID], reg)

	return func(ctx context.Context) {
		m.remove(ctx, groupID, memberID, reg)
	}
}

// remove deregisters one registration, leaving the member's others in place.
func (m *StreamManager[S]) remove(ctx context.Context, groupID, memberID string, reg *registration[S]) {
	_, op := m.o11y.Begin(ctx,
		observability.WithValue("group_id", groupID),
		observability.WithValue("member_id", memberID),
	)
	defer op.End()

	m.mu.Lock()
	defer m.mu.Unlock()

	groupStreams := m.streams[groupID]

	i := slices.Index(groupStreams[memberID], reg)
	if i < 0 {
		return
	}

	groupStreams[memberID] = slices.Delete(groupStreams[memberID], i, i+1)
	if len(groupStreams[memberID]) == 0 {
		delete(groupStreams, memberID)
	}
	if len(groupStreams) == 0 {
		delete(m.streams, groupID)
	}
}

// CloseAll empties the registry and closes every stream that was in it, returning
// the joined Close failures.
//
// Streams are closed concurrently, so one whose Close is waiting out a stalled
// client does not hold up the rest. If ctx ends first, CloseAll returns with its
// error joined in: by then every stream has been deregistered and had Close
// called, and the stragglers finish on their own.
//
// The manager is still usable afterwards. A caller that is shutting down has to
// stop adding streams itself.
func (m *StreamManager[S]) CloseAll(ctx context.Context) error {
	ctx, op := m.o11y.Begin(ctx)
	defer op.End()

	m.mu.Lock()
	registered := m.streams
	m.streams = make(map[string]map[string][]*registration[S])
	m.mu.Unlock()

	var streams []S
	for _, groupStreams := range registered {
		for _, regs := range groupStreams {
			streams = appendStreams(streams, regs)
		}
	}

	op.Set(keys.LengthKey, len(streams))

	// Buffered to hold every result, so a Close that outlasts ctx still has
	// somewhere to put its answer and its goroutine ends.
	results := make(chan error, len(streams))
	for _, s := range streams {
		go func() { results <- s.Close() }()
	}

	var errs []error
	for range streams {
		select {
		case err := <-results:
			if err != nil {
				op.Acknowledge(err, "closing stream")
				errs = append(errs, err)
			}
		case <-ctx.Done():
			errs = append(errs, op.Error(ctx.Err(), "waiting for streams to close"))

			return platformerrors.Join(errs...)
		}
	}

	return platformerrors.Join(errs...)
}

// GetMemberStreams returns all of a member's streams in a group, oldest first.
func (m *StreamManager[S]) GetMemberStreams(ctx context.Context, groupID, memberID string) []S {
	_, op := m.o11y.Begin(ctx,
		observability.WithValue("group_id", groupID),
		observability.WithValue("member_id", memberID),
	)
	defer op.End()

	streams := m.memberStreams(groupID, memberID)

	op.Set(keys.LengthKey, len(streams))

	return streams
}

// GetGroupStreams returns all streams for a group.
func (m *StreamManager[S]) GetGroupStreams(ctx context.Context, groupID string) []S {
	_, op := m.o11y.Begin(ctx)
	defer op.End()

	streams := m.groupStreams(groupID)

	op.Set("group_id", groupID).Set(keys.LengthKey, len(streams))

	return streams
}

// BroadcastToGroup sends an event to all streams in a group, and returns the
// joined Send failures of the streams that did not take it.
//
// Taking an event means queueing it: see EventStream.Send. A client that has
// stopped reading does not delay the others, and is reported here once its queue
// fills and its stream closes.
//
// A single stream's failure does not halt the broadcast: every stream in the
// snapshot is attempted, and the failures are joined at the end. A caller that
// gets a non-nil error therefore knows the event reached a subset, and can read
// which sends failed off the joined error; a group with no streams, or one where
// every send succeeded, returns nil.
func (m *StreamManager[S]) BroadcastToGroup(ctx context.Context, groupID string, event *Event) error {
	ctx, op := m.o11y.Begin(ctx,
		observability.WithValue("group_id", groupID),
		observability.WithValue("event.type", event.Type),
	)
	defer op.End()

	streams := m.groupStreams(groupID)
	if len(streams) == 0 {
		return nil
	}

	op.Set(keys.LengthKey, len(streams))

	return sendToAll(ctx, op, streams, event)
}

// BroadcastToGroupFiltered sends an event to streams in a group for which
// includeFunc returns true, and returns the joined Send failures of the included
// streams that did not take it.
//
// As with BroadcastToGroup, a single stream's failure does not halt the
// broadcast: every included stream in the snapshot is attempted, and the
// failures are joined at the end. Streams includeFunc excluded contribute
// nothing, so a filter that matches nobody returns nil, as does one where every
// included send succeeded.
//
// includeFunc is asked once per member, and its answer covers every stream that
// member holds.
func (m *StreamManager[S]) BroadcastToGroupFiltered(ctx context.Context, groupID string, event *Event, includeFunc func(memberID string) bool) error {
	ctx, op := m.o11y.Begin(ctx,
		observability.WithValue("group_id", groupID),
		observability.WithValue("event.type", event.Type),
	)
	defer op.End()

	// Snapshot the group under the lock, then release it before calling out to
	// includeFunc or sending.
	m.mu.RLock()
	members := make(map[string][]S, len(m.streams[groupID]))
	for memberID, regs := range m.streams[groupID] {
		members[memberID] = appendStreams(nil, regs)
	}
	m.mu.RUnlock()

	var included []S
	for memberID, streams := range members {
		if includeFunc(memberID) {
			included = append(included, streams...)
		}
	}

	return sendToAll(ctx, op, included, event)
}

// SendToMember sends an event to every stream a member holds in a group, and
// returns the joined Send failures of the streams that did not take it.
//
// As with BroadcastToGroup, one stream's failure does not stop the others, so a
// non-nil error means the event reached a subset of the member's streams. A member
// with no streams at all is ErrNoSuchMember.
func (m *StreamManager[S]) SendToMember(ctx context.Context, groupID, memberID string, event *Event) error {
	ctx, op := m.o11y.Begin(ctx,
		observability.WithValue("group_id", groupID),
		observability.WithValue("member_id", memberID),
		observability.WithValue("event.type", event.Type),
	)
	defer op.End()

	streams := m.memberStreams(groupID, memberID)
	if len(streams) == 0 {
		return op.Error(ErrNoSuchMember, "sending event to member")
	}

	return sendToAll(ctx, op, streams, event)
}

// GroupHasStreams returns whether a group has any active streams.
func (m *StreamManager[S]) GroupHasStreams(ctx context.Context, groupID string) bool {
	_, op := m.o11y.Begin(ctx, observability.WithValue("group_id", groupID))
	defer op.End()

	m.mu.RLock()
	defer m.mu.RUnlock()

	return len(m.streams[groupID]) > 0
}

// GetStreamCount returns the number of streams for a group, counting each of a
// member's streams.
func (m *StreamManager[S]) GetStreamCount(ctx context.Context, groupID string) int {
	_, op := m.o11y.Begin(ctx)
	defer op.End()

	m.mu.RLock()
	defer m.mu.RUnlock()

	var count int
	for _, regs := range m.streams[groupID] {
		count += len(regs)
	}

	op.Set("group_id", groupID).Set(keys.LengthKey, count)

	return count
}

// groupStreams snapshots a group's streams under the lock and releases it before
// returning: a stalled client must never hold the manager lock and block
// registration.
func (m *StreamManager[S]) groupStreams(groupID string) []S {
	m.mu.RLock()
	defer m.mu.RUnlock()

	var streams []S
	for _, regs := range m.streams[groupID] {
		streams = appendStreams(streams, regs)
	}

	return streams
}

// memberStreams is groupStreams for a single member.
func (m *StreamManager[S]) memberStreams(groupID, memberID string) []S {
	m.mu.RLock()
	defer m.mu.RUnlock()

	return appendStreams(nil, m.streams[groupID][memberID])
}

func appendStreams[S EventStream](dst []S, regs []*registration[S]) []S {
	for _, reg := range regs {
		dst = append(dst, reg.stream)
	}

	return dst
}

// sendToAll attempts every stream, recording each failure on op and returning them
// joined.
func sendToAll[S EventStream](ctx context.Context, op observability.Operation, streams []S, event *Event) error {
	var errs []error
	for _, s := range streams {
		if err := s.Send(ctx, event); err != nil {
			op.Acknowledge(err, "sending event to stream")
			errs = append(errs, err)
		}
	}

	return platformerrors.Join(errs...)
}
