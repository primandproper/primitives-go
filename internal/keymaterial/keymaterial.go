/*
Package keymaterial holds the keys a deployment configures directly, and decodes
them. It is what tokenscfg.KeysConfig and encryptioncfg.KeysConfig share, so that
the two cannot come to disagree about how a key is spelled.

Every error it returns names a key by its ID, or by its position in the list or
the file, and never shows any part of the key.
*/
package keymaterial

import (
	"bytes"
	"encoding"
	"encoding/base64"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/internal/secret"

	"github.com/BurntSushi/toml"
	"go.yaml.in/yaml/v4"
)

const (
	// entrySeparator and idSeparator are the ones the environment parser splits
	// any other map on. Neither is in a base64 alphabet.
	entrySeparator = ","
	idSeparator    = ":"
)

// Keys is base64-encoded key material by key ID. A map[string]config.Secret is
// assignable to it.
//
// It is a named type because a plain map puts keys in error messages: given a
// value with no key ID, the environment parser quotes the whole value, and the
// YAML decoder quotes the start of it. Reading its own text and YAML avoids both.
// It reads its own JSON and TOML because those decoders refuse an object for a type
// that reads text.
type Keys map[string]secret.Secret

var (
	_ encoding.TextUnmarshaler = (*Keys)(nil)
	_ json.Unmarshaler         = (*Keys)(nil)
	_ yaml.Unmarshaler         = (*Keys)(nil)
	_ toml.Unmarshaler         = (*Keys)(nil)
)

// UnmarshalText reads "k1:<base64>,k2:<base64>", which is how the environment
// spells Keys. It replaces whatever k held.
//
// Space around an ID or a key is dropped, because an ID that kept it would match
// nothing. A repeated ID is refused: keeping either key would lose the other, and
// nothing would say so until something needed it.
func (k *Keys) UnmarshalText(text []byte) error {
	if len(text) == 0 {
		*k = nil

		return nil
	}

	keys := Keys{}

	for i, entry := range strings.Split(string(text), entrySeparator) {
		id, value, found := strings.Cut(entry, idSeparator)

		id = strings.TrimSpace(id)
		if !found || id == "" {
			return errors.Newf(`key %d of the list has no key ID: write each as "id:base64"`, i+1)
		}

		if _, repeated := keys[id]; repeated {
			return errors.Newf("key %q is in the list more than once", id)
		}

		keys[id] = secret.Secret(strings.TrimSpace(value))
	}

	*k = keys

	return nil
}

// UnmarshalJSON reads an object of key ID to key. It reads the object member by
// member because encoding/json keeps the last of a repeated ID and says nothing.
func (k *Keys) UnmarshalJSON(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))

	start, err := dec.Token()
	if err != nil {
		return err
	}

	if start == nil {
		*k = nil

		return nil
	}

	if start != json.Delim('{') {
		return errors.New("keys must be an object of key ID to key")
	}

	keys := Keys{}

	for dec.More() {
		var member json.Token
		if member, err = dec.Token(); err != nil {
			return err
		}

		id, isString := member.(string)
		if !isString {
			return errors.New("a key ID must be a string")
		}

		if _, repeated := keys[id]; repeated {
			return errors.Newf("key %q is in the object more than once", id)
		}

		var value secret.Secret
		if err = dec.Decode(&value); err != nil {
			return errors.Wrapf(err, "key %q", id)
		}

		keys[id] = value
	}

	// Into what is there already, as decoding into any other map does.
	if *k == nil {
		*k = keys
	} else {
		maps.Copy(*k, keys)
	}

	return nil
}

// UnmarshalYAML reads a mapping of key ID to key.
func (k *Keys) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return errors.New("keys must be a mapping of key ID to key")
	}

	if err := refuseTags(node, map[*yaml.Node]struct{}{}); err != nil {
		return err
	}

	return node.Decode((*map[string]secret.Secret)(k))
}

// refuseTags refuses a scalar under node that is explicitly tagged as anything but
// a string, because the decoder quotes a value that does not fit its tag. It
// follows aliases, which is how a merged mapping is reached, and seen is what
// stops it at one that contains itself.
func refuseTags(node *yaml.Node, seen map[*yaml.Node]struct{}) error {
	if _, ok := seen[node]; ok {
		return nil
	}

	seen[node] = struct{}{}

	if node.Kind == yaml.AliasNode {
		return refuseTags(node.Alias, seen)
	}

	if node.Kind == yaml.ScalarNode && node.Style&yaml.TaggedStyle != 0 && node.ShortTag() != "!!str" {
		return errors.Newf("line %d: key IDs and keys must be strings, and one is tagged as something else", node.Line)
	}

	for _, child := range node.Content {
		if err := refuseTags(child, seen); err != nil {
			return err
		}
	}

	return nil
}

// UnmarshalTOML reads a table of key ID to key.
func (k *Keys) UnmarshalTOML(data any) error {
	table, ok := data.(map[string]any)
	if !ok {
		return errors.Newf("keys are a %T, must be a table of key ID to key", data)
	}

	keys := make(Keys, len(table))

	for _, id := range slices.Sorted(maps.Keys(table)) {
		value, isString := table[id].(string)
		if !isString {
			return errors.Newf("key %q is a %T, must be a string", id, table[id])
		}

		keys[id] = secret.Secret(value)
	}

	*k = keys

	return nil
}

// Decode decodes every key, as the ID and material types of the caller's keyset.
//
// It refuses no keys at all, a key that is empty, and one that is not base64. It
// does not check a key's length, which depends on what the key is for.
func Decode[ID ~string, Material ~[]byte](keys Keys) (map[ID]Material, error) {
	if len(keys) == 0 {
		return nil, errors.Wrap(errors.ErrEmptyInputProvided, "no keys configured")
	}

	decoded := make(map[ID]Material, len(keys))

	// Sorted so a config with several mistakes reports the same one every time.
	for _, id := range slices.Sorted(maps.Keys(keys)) {
		material, err := decode(keys[id].Reveal())
		if err != nil {
			return nil, errors.Wrapf(err, "key %q", id)
		}

		decoded[ID(id)] = material
	}

	return decoded, nil
}

// decode decodes base64 in the standard or the URL alphabet, padded or not.
func decode(value string) ([]byte, error) {
	enc := base64.StdEncoding
	if strings.ContainsAny(value, "-_") {
		enc = base64.URLEncoding
	}

	if !strings.Contains(value, "=") {
		enc = enc.WithPadding(base64.NoPadding)
	}

	material, err := enc.DecodeString(value)
	if err != nil {
		// The decoder's error gives only the offset of the first bad character.
		return nil, errors.Wrapf(errors.ErrUnrecognizedInputValue, "not base64: %v", err)
	}

	if len(material) == 0 {
		return nil, errors.Wrap(errors.ErrEmptyInputParameter, "no key material")
	}

	return material, nil
}
