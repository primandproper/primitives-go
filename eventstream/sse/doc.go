/*
Package sse upgrades an HTTP request to a Server-Sent Events stream.

It is the send-only half of eventstream's two transports. Upgrader satisfies
eventstream.EventStreamUpgrader and not the bidirectional one, because SSE has
no client-to-server channel: a client that needs to talk back does so with an
ordinary request, or uses the websocket sibling.

Choosing it commits a caller to plain HTTP with no handshake, no subprotocol
negotiation, and no dependency beyond net/http — a stream survives proxies and
corporate middleboxes that refuse an Upgrade. What it costs is listed below.

# The response is committed at upgrade time

UpgradeToEventStream writes the text/event-stream headers and flushes before it
returns, so by the time a handler has a stream it can no longer choose a status
code. Anything that could fail the request has to fail before the upgrade.

The ResponseWriter must also implement http.Flusher. That check happens first,
before anything is written, and it is the only failure the upgrade reports while
a handler still has a status code to answer with. An Upgrader built with
WithReconnectDelay writes one frame before it flushes, and a write that fails
there is returned too — but by then the response is committed, so a handler that
receives that error has nothing left to say and can only abandon the request.
That is the only other error the upgrade reports.

# Reconnect timing

A client reconnects on its own when the stream drops, after waiting an interval
the HTML specification declines to fix: "an implementation-defined value,
probably in the region of a few seconds", which is three seconds in Chromium and
WebKit and five in Gecko. The server is the only party that knows which way that
number is wrong — too eager for a fleet reconnecting into a proxy that has just
restarted, too slow for a stream a person is watching — and WithReconnectDelay
is how it says so:

	delay, err := sse.NewReconnectDelay(15 * time.Second)
	if err != nil {
		return err
	}

	upgrader := sse.NewUpgrader(sse.WithReconnectDelay(delay))

Every stream that Upgrader produces then opens with a "retry:" field carrying the
delay in milliseconds, which a client adopts as its reconnection time and keeps
until told otherwise. The value belongs to the client's stream object rather than
to the page, so a reload starts over at the implementation default — but each
reconnect is a new request and so a new upgrade, which delivers the field again.

Naming no delay emits no "retry:" at all and leaves the client on its own
default. That is what every caller had before the option existed and is still
what an Upgrader built without it does.

The delay is a ReconnectDelay rather than a time.Duration, which is what keeps
NewUpgrader infallible: the one value this package refuses is refused where the
value is made, so an option that exists is an option that applies. The zero
ReconnectDelay is the absent one — no accepted delay is zero, so "never named
one" and "named zero" are distinct values here rather than the single one a bare
Duration would render them as.

The field carries whole milliseconds, so a delay is truncated toward zero: 1500µs
emits "retry: 1". Below a millisecond the truncation reaches "retry: 0", which is
a well-formed instruction to reconnect immediately and is honored as one, so that
band is refused by NewReconnectDelay instead — a delay under a millisecond, zero
and negative included, returns an error matching ErrInvalidReconnectDelay. The
floor also catches the unit slip that produces it, NewReconnectDelay(3000)
written for "three seconds", which is three microseconds.

There is no upper bound. A long delay is a coherent instruction to wait a long
time, and which values are unreasonable is a judgment this package has no
information to make. The value is advisory in the other direction too: it is what
a conforming client is told to use, a non-browser client is free to ignore it,
and nothing here observes whether it was honored.

# A client that falls behind is disconnected

Send queues an event and returns; a goroutine belonging to the stream does the
writing. A nil error means the event was queued, not that it arrived. The queue
holds 256 events. One more than that closes the stream, fails the Send with
eventstream.ErrSendQueueFull, and adds to the sse_stream_queue_overflows
counter that WithMetricsProvider enables. So does a write that takes longer than ten
seconds or fails, except that nothing is counted. In every case Done fires, and the
client has to reconnect.

The ten seconds apply to each write, and no deadline is left set between them. They
replace http.Server.WriteTimeout from the first event on, so that setting no longer
ends a stream that is receiving events. Middleware that wraps the ResponseWriter
has to implement Unwrap for the deadline to be set at all.

# There is no keepalive, and no comment frame

Nothing is written when there are no events. A client that has gone away is
discovered on the next write, and an idle connection is at the mercy of whatever
proxy timeout sits in front of it — this package sends no comment frames and no
pings, and Done fires from the request's own context rather than from any
liveness check. The websocket sibling pings on an interval and closes a stream
whose peer stops answering; that is the substantive difference between the two
for a long-lived, low-traffic stream.

Nor will there be a comment frame (": text"), the conventional SSE keepalive.
That is a decision rather than an omission, for two reasons. A stream is handed
back as eventstream.EventStream, an interface the websocket sibling satisfies
too and which has no room for an SSE-only Comment method, so the method would be
reachable only through a type assertion by a caller that had already committed
to this transport. And the one thing a comment is genuinely for is served by
what is already here: an event with an empty payload and a type of its own goes
through Send, keeps the connection warm, and is ignored by a client listening for
no such type. A caller that wants a heartbeat writes one on a ticker and picks
its own type; a caller that wants the transport to run one has described the
websocket sibling.

# Framing

An event is written as an optional "event:" line and one "data:" line per line
of payload, terminated by a blank line. CR and CRLF are normalized to LF and the
event type has its newlines stripped, so neither a multi-line payload nor an
attacker-supplied type can break the framing or inject additional SSE fields.

A configured reconnect delay is written once, ahead of all of that, as a lone
"retry:" field followed by a blank line. A blank line with nothing buffered
before it dispatches no event, so the frame sets the client's reconnection time
and delivers nothing to a handler — it is well-formed on its own and does not
need an event to carry it.

No "id:" field is emitted. A client reconnecting therefore has no Last-Event-ID
to send and no way to ask for what it missed; a stream resumes as a new one from
the present moment.

Close fires Done so the handler unblocks, and gives the client a second to take
what is already queued. It writes nothing else to the client, which learns of the
close when the response body ends.

# The handler must Close the stream before it returns

A stream writes to the handler's http.ResponseWriter, and net/http reclaims that
writer as soon as the handler returns: its buffer goes back into a pool and can
be handed to the next connection. Done firing does not mean the stream has
finished writing — an event picked up a moment before the client went away is
still on its way out — so a handler that returns on Done alone can leave that
write going into a recycled buffer, which is one client's bytes in another
client's response, or a crash.

Close is the barrier. It waits for a write already in progress to end, and
every Send after it returns an error without writing, so a handler that closes
the stream before returning hands net/http a writer nothing is touching:

	stream, err := upgrader.UpgradeToEventStream(w, r)
	if err != nil {
		return err
	}
	defer stream.Close()

	<-stream.Done()

A write blocked on a stalled client is cut off after a second, so Close does not
hold the handler open for longer than that. Where the ResponseWriter does not
support deadlines the write cannot be cut off, and Close waits until it fails.
*/
package sse
