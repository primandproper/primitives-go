package sqs

import (
	"context"
	"strconv"
	"sync"
	"time"

	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"
)

const (
	// lookupTimeout bounds one attempt to read the queue's visibility timeout,
	// which holds up receiving.
	lookupTimeout = 5 * time.Second
	// lookupRetryInterval is how long to go without a heartbeat before trying
	// again to read the queue's visibility timeout.
	lookupRetryInterval = time.Minute
	// releaseTimeout bounds giving messages back, which holds up Close.
	releaseTimeout = 5 * time.Second
)

// heldMessages are the messages a consumer has received and whose handlers have
// not returned, including those still waiting for one. A heartbeat keeps them
// hidden from other consumers.
//
// ensureHeartbeat and release are for the consume loop alone. The rest is safe for
// concurrent use.
type heldMessages struct {
	o11y     observability.Observer
	receiver messageReceiver
	messages map[*types.Message]struct{}
	// stop ends the heartbeat and waits for it. Nil until there is one.
	stop     func()
	lookupAt time.Time
	queueURL string
	// timeout is zero until it is known.
	timeout time.Duration
	mu      sync.Mutex
	// decided says that there is a heartbeat, or that there is to be none.
	decided bool
}

func newHeldMessages(o11y observability.Observer, receiver messageReceiver, queueURL string, cfg Config) *heldMessages {
	return &heldMessages{
		o11y:     o11y,
		receiver: receiver,
		messages: map[*types.Message]struct{}{},
		queueURL: queueURL,
		timeout:  cfg.VisibilityTimeout.Duration(),
		decided:  cfg.DisableHeartbeat,
	}
}

func (h *heldMessages) add(messages ...*types.Message) {
	h.mu.Lock()
	defer h.mu.Unlock()

	for _, msg := range messages {
		h.messages[msg] = struct{}{}
	}
}

// remove forgets msg, and reports whether it was held.
func (h *heldMessages) remove(msg *types.Message) bool {
	h.mu.Lock()
	defer h.mu.Unlock()

	_, ok := h.messages[msg]
	delete(h.messages, msg)

	return ok
}

func (h *heldMessages) snapshot() []*types.Message {
	h.mu.Lock()
	defer h.mu.Unlock()

	messages := make([]*types.Message, 0, len(h.messages))
	for msg := range h.messages {
		messages = append(messages, msg)
	}

	return messages
}

// ensureHeartbeat starts the heartbeat, if there is to be one and it is not
// running. Without a configured visibility timeout it has to ask the queue for its
// own first. A consumer that cannot find out goes on without a heartbeat, and
// tries again later.
func (h *heldMessages) ensureHeartbeat(ctx context.Context) {
	if h.decided || time.Now().Before(h.lookupAt) {
		return
	}

	if h.timeout == 0 {
		timeout, err := h.queueTimeout(ctx)
		if err != nil {
			if ctx.Err() == nil {
				h.o11y.Logger().Error("reading the SQS queue's visibility timeout, without which messages are not kept hidden while they are handled", err)
			}

			h.lookupAt = time.Now().Add(lookupRetryInterval)

			return
		}

		h.timeout = timeout
	}

	h.decided = true

	// A queue that hides nothing has nothing to extend.
	if h.timeout <= 0 {
		return
	}

	// Outlives ctx, because the handlers running when ctx ends do.
	beatCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))

	var wg sync.WaitGroup

	wg.Go(func() { h.beat(beatCtx) })

	h.stop = func() {
		cancel()
		wg.Wait()
	}
}

func (h *heldMessages) queueTimeout(ctx context.Context) (time.Duration, error) {
	ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()

	output, err := h.receiver.GetQueueAttributes(ctx, &sqs.GetQueueAttributesInput{
		QueueUrl:       aws.String(h.queueURL),
		AttributeNames: []types.QueueAttributeName{types.QueueAttributeNameVisibilityTimeout},
	})
	if err != nil {
		return 0, errors.Wrap(err, "getting SQS queue attributes")
	}

	seconds, err := strconv.Atoi(output.Attributes[string(types.QueueAttributeNameVisibilityTimeout)])
	if err != nil {
		return 0, errors.Wrap(err, "parsing the visibility timeout")
	}

	return time.Duration(seconds) * time.Second, nil
}

// beat extends every held message twice per visibility timeout until ctx is done.
func (h *heldMessages) beat(ctx context.Context) {
	interval := h.timeout / 2

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			// Bounded, so that one stuck request does not cost the next beat.
			callCtx, cancel := context.WithTimeout(ctx, interval)
			h.changeVisibility(callCtx, h.timeout)
			cancel()
		}
	}
}

// release ends the heartbeat and gives back whatever is still held, so that
// another consumer need not wait for the visibility timeout. It works after ctx is
// done, and failing costs only that wait.
func (h *heldMessages) release(ctx context.Context) {
	// First, because a beat landing after the release would hide the messages
	// again.
	if h.stop != nil {
		h.stop()
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseTimeout)
	defer cancel()

	h.changeVisibility(ctx, 0)
}

// changeVisibility hides every held message for timeout from now.
func (h *heldMessages) changeVisibility(ctx context.Context, timeout time.Duration) {
	held := h.snapshot()

	for start := 0; start < len(held); start += maxBatchSize {
		batch := held[start:min(start+maxBatchSize, len(held))]

		entries := make([]types.ChangeMessageVisibilityBatchRequestEntry, len(batch))
		for i, msg := range batch {
			entries[i] = types.ChangeMessageVisibilityBatchRequestEntry{
				Id:                aws.String(strconv.Itoa(i)),
				ReceiptHandle:     msg.ReceiptHandle,
				VisibilityTimeout: wholeSeconds(timeout),
			}
		}

		output, err := h.receiver.ChangeMessageVisibilityBatch(ctx, &sqs.ChangeMessageVisibilityBatchInput{
			QueueUrl: aws.String(h.queueURL),
			Entries:  entries,
		})
		if err != nil {
			// Canceled only by release, which is about to do this itself.
			if !errors.Is(ctx.Err(), context.Canceled) {
				h.o11y.Logger().Error("changing the visibility of SQS messages", err)
			}

			continue
		}

		for i := range output.Failed {
			h.changeFailed(batch, &output.Failed[i])
		}
	}
}

// changeFailed reports one message whose visibility could not be changed. A
// message that was settled while the request was in flight is not a failure.
func (h *heldMessages) changeFailed(batch []*types.Message, failure *types.BatchResultErrorEntry) {
	i, err := strconv.Atoi(aws.ToString(failure.Id))
	if err != nil || i < 0 || i >= len(batch) {
		return
	}

	// The sender's fault means that SQS no longer considers the message ours, or
	// that it has been hidden for the 12 hours it can be. Asking again would only
	// fail again.
	if failure.SenderFault {
		if !h.remove(batch[i]) {
			return
		}
	} else if !h.holds(batch[i]) {
		return
	}

	h.o11y.Logger().Error("changing the visibility of an SQS message", errors.Newf(
		"message %q: %s: %s", aws.ToString(batch[i].MessageId), aws.ToString(failure.Code), aws.ToString(failure.Message),
	))
}

func (h *heldMessages) holds(msg *types.Message) bool {
	h.mu.Lock()
	defer h.mu.Unlock()

	_, ok := h.messages[msg]

	return ok
}

// wholeSeconds renders a visibility timeout for SQS. Config's validation, or the
// queue's own limits, keep it within 12 hours.
func wholeSeconds(d time.Duration) int32 {
	return int32(d / time.Second)
}
