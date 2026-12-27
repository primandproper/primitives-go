package grpc

import (
	"maps"
	"slices"
	"testing"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
	"pgregory.net/rapid"
)

// propertyPartGen draws a method or a principal. Short strings over a small
// alphabet make it common for two calls to differ only in where one part ends
// and the next begins, which is what the length prefixes are for.
func propertyPartGen() *rapid.Generator[string] {
	return rapid.OneOf(
		rapid.StringOfN(rapid.RuneFrom([]rune("ab/:1")), 0, 3, -1),
		rapid.String(),
	)
}

// propertyMessageGen draws a message with a map in it, the field whose order on
// the wire is not fixed. Strings are valid UTF-8, as a proto string has to be.
func propertyMessageGen() *rapid.Generator[*structpb.Struct] {
	return rapid.Custom(func(t *rapid.T) *structpb.Struct {
		key := rapid.OneOf(rapid.SampledFrom([]string{"a", "b", "c"}), rapid.String())
		value := rapid.OneOf(
			rapid.Map(rapid.String(), structpb.NewStringValue),
			rapid.Map(rapid.Float64(), structpb.NewNumberValue),
			rapid.Map(rapid.Bool(), structpb.NewBoolValue),
			rapid.Just(structpb.NewNullValue()),
		)

		return &structpb.Struct{Fields: rapid.MapOfN(key, value, 0, 5).Draw(t, "fields")}
	})
}

// TestProperty_Fingerprint_SeparatesCalls gives the second call some of the
// first's parts and draws the others afresh. Moving the whole principal into the
// method leaves the two together spelling the same thing.
func TestProperty_Fingerprint_SeparatesCalls(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		firstMethod := propertyPartGen().Draw(t, "first method")
		firstPrincipal := propertyPartGen().Draw(t, "first principal")
		firstMessage := propertyMessageGen().Draw(t, "first message")

		secondMethod := rapid.OneOf(rapid.Just(firstMethod), propertyPartGen()).Draw(t, "second method")
		secondPrincipal := rapid.OneOf(rapid.Just(firstPrincipal), propertyPartGen()).Draw(t, "second principal")
		secondMessage := rapid.OneOf(rapid.Just(firstMessage), propertyMessageGen()).Draw(t, "second message")

		if rapid.Bool().Draw(t, "move the boundary") {
			secondMethod, secondPrincipal = firstMethod+firstPrincipal, ""
		}

		first, err := fingerprint(firstMethod, firstPrincipal, firstMessage)
		must.NoError(t, err)

		second, err := fingerprint(secondMethod, secondPrincipal, secondMessage)
		must.NoError(t, err)

		same := firstMethod == secondMethod &&
			firstPrincipal == secondPrincipal &&
			proto.Equal(firstMessage, secondMessage)

		// One direction only: proto.Equal calls 0 and -0 equal, and they are
		// different bytes.
		if !same {
			test.NotEqOp(t, first, second)
		}
	})
}

// TestProperty_Fingerprint_IgnoresMapOrder rebuilds the message with its map
// filled in another order, as a client that retries may.
func TestProperty_Fingerprint_IgnoresMapOrder(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		message := propertyMessageGen().Draw(t, "message")

		rebuilt := &structpb.Struct{Fields: map[string]*structpb.Value{}}
		for _, key := range rapid.Permutation(slices.Sorted(maps.Keys(message.GetFields()))).Draw(t, "order") {
			rebuilt.Fields[key] = message.GetFields()[key]
		}

		first, err := fingerprint(testMethod, "alice", message)
		must.NoError(t, err)

		second, err := fingerprint(testMethod, "alice", rebuilt)
		must.NoError(t, err)

		test.EqOp(t, first, second)
	})
}
