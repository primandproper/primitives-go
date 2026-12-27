package redis

import (
	"encoding/json"
	"strings"

	"github.com/primandproper/primitives-go/v3/messagequeue"
)

// framePrefix opens every message this package publishes. It is followed by a
// frameHeader as one line of JSON, and then by the body, byte for byte.
//
// The trailing number is the format's version. A consumer reads only the ones it
// knows, so a change to the layout needs a new number.
const framePrefix = "primitives-go/messagequeue/1 "

// frameHeader is what other brokers carry beside a body and Redis cannot.
type frameHeader struct {
	Attributes map[string]string `json:"attributes,omitempty"`
	ID         string            `json:"id"`
}

// frame puts header in front of body.
func frame(header frameHeader, body []byte) ([]byte, error) {
	// JSON escapes newlines inside strings, so the first one ends the header.
	encoded, err := json.Marshal(header)
	if err != nil {
		return nil, err
	}

	framed := make([]byte, 0, len(framePrefix)+len(encoded)+1+len(body))
	framed = append(framed, framePrefix...)
	framed = append(framed, encoded...)
	framed = append(framed, '\n')

	return append(framed, body...), nil
}

// unframe reads what frame wrote. A payload in any other shape came from some
// other Redis client, and is a message whose whole payload is its body.
func unframe(payload string) messagequeue.Message {
	// Redis pub/sub never redelivers, so every delivery is the first.
	bare := messagequeue.Message{Body: []byte(payload), Attempt: 1}

	framed, ok := strings.CutPrefix(payload, framePrefix)
	if !ok {
		return bare
	}

	encoded, body, ok := strings.Cut(framed, "\n")
	if !ok {
		return bare
	}

	var header frameHeader
	if err := json.Unmarshal([]byte(encoded), &header); err != nil {
		return bare
	}

	return messagequeue.Message{ID: header.ID, Attributes: header.Attributes, Body: []byte(body), Attempt: 1}
}
