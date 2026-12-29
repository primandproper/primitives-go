package config

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

type (
	projectNoSecrets struct {
		When time.Time
		Name string
	}

	// ProjectEmbedded is exported so that it can be embedded and promoted.
	ProjectEmbedded struct {
		Token Secret `json:"token,omitzero"`
		Shown string `json:"shown"`
	}

	projectWithEmbedded struct {
		ProjectEmbedded

		Wait time.Duration `json:"wait"`
	}

	projectRecursive struct {
		Next *projectRecursive
		Key  Secret
	}

	projectEmbedsUnexported struct {
		projectNoSecrets

		Key Secret
	}

	projectKeyedBySecret struct {
		ByKey map[Secret]string
	}

	projectArray struct {
		Keys [2]Secret `json:"keys"`
	}
)

func TestProjectSecrets(T *testing.T) {
	T.Parallel()

	T.Run("returns a type without secrets as it is", func(t *testing.T) {
		t.Parallel()

		cfg := &projectNoSecrets{Name: "x"}

		for _, handling := range []secretHandling{omitSecrets, revealSecrets} {
			projected, err := projectSecrets(cfg, handling)
			must.NoError(t, err)
			test.EqOp(t, any(cfg), projected)
		}
	})

	T.Run("does not write to the config it projects", func(t *testing.T) {
		t.Parallel()

		cfg := sampleSecretConfig()

		_, err := projectSecrets(cfg, revealSecrets)
		must.NoError(t, err)
		_, err = projectSecrets(cfg, omitSecrets)
		must.NoError(t, err)

		test.Eq(t, sampleSecretConfig(), cfg)
	})

	T.Run("reveals nested, pointed-to, sliced and mapped secrets", func(t *testing.T) {
		t.Parallel()

		projected, err := projectSecrets(sampleSecretConfig(), revealSecrets)
		must.NoError(t, err)

		out, err := json.Marshal(projected)
		must.NoError(t, err)

		var got secretConfig
		must.NoError(t, json.Unmarshal(out, &got))
		test.Eq(t, sampleSecretConfig(), &got)
	})

	T.Run("omits them, leaving everything else", func(t *testing.T) {
		t.Parallel()

		projected, err := projectSecrets(sampleSecretConfig(), omitSecrets)
		must.NoError(t, err)

		out, err := json.Marshal(projected)
		must.NoError(t, err)

		test.EqOp(t, `{"database":{"host":"db.example.com"},"name":"app"}`, string(out))
	})

	T.Run("keeps an embedded struct promoted, and a type it reuses marshaling as before", func(t *testing.T) {
		t.Parallel()

		cfg := &projectWithEmbedded{Token: "t", Shown: "s", Wait: time.Second}

		revealed, err := projectSecrets(cfg, revealSecrets)
		must.NoError(t, err)

		out, err := json.Marshal(revealed)
		must.NoError(t, err)
		test.EqOp(t, `{"token":"t","shown":"s","wait":1000000000}`, string(out))

		omitted, err := projectSecrets(cfg, omitSecrets)
		must.NoError(t, err)

		out, err = json.Marshal(omitted)
		must.NoError(t, err)
		test.EqOp(t, `{"shown":"s","wait":1000000000}`, string(out))
	})

	T.Run("reveals an array of secrets", func(t *testing.T) {
		t.Parallel()

		projected, err := projectSecrets(&projectArray{Keys: [2]Secret{"a", "b"}}, revealSecrets)
		must.NoError(t, err)

		out, err := json.Marshal(projected)
		must.NoError(t, err)
		test.EqOp(t, `{"keys":["a","b"]}`, string(out))
	})

	T.Run("refuses what reflect cannot rebuild", func(t *testing.T) {
		t.Parallel()

		for name, cfg := range map[string]any{
			"a recursive type":           &projectRecursive{Key: "k"},
			"an unexported embedded one": &projectEmbedsUnexported{Key: "k"},
			"a map keyed by a Secret":    &projectKeyedBySecret{},
		} {
			_, err := projectSecrets(cfg, revealSecrets)
			test.Error(t, err, test.Sprint(name))
		}

		// Omitting a bare Secret leaves nothing to marshal.
		_, err := projectSecrets(new(Secret), omitSecrets)
		test.Error(t, err)
	})

	T.Run("a nil config projects to itself", func(t *testing.T) {
		t.Parallel()

		projected, err := projectSecrets(nil, revealSecrets)
		must.NoError(t, err)
		test.Nil(t, projected)
	})
}

func TestRender_SecretsInAShapeProjectionRefuses(T *testing.T) {
	T.Parallel()

	T.Run("withholding them falls back to the type's own marshaling", func(t *testing.T) {
		t.Parallel()

		path := t.TempDir() + "/config.json"
		cfg := &projectRecursive{Key: secretValue}

		must.NoError(t, RenderJSONFiles(t.Context(), []Environment[projectRecursive]{{Config: cfg, Name: "test", Path: path}}))

		loaded, err := LoadFromJSONFile[projectRecursive](t.Context(), path)
		must.NoError(t, err)
		test.EqOp(t, "", loaded.Key.Reveal())
	})

	T.Run("revealing them is an error rather than a file without them", func(t *testing.T) {
		t.Parallel()

		path := t.TempDir() + "/config.json"
		cfg := &projectRecursive{Key: secretValue}

		err := RenderJSONFiles(t.Context(), []Environment[projectRecursive]{{Config: cfg, Name: "test", Path: path}}, WithSecretsRevealed())
		must.Error(t, err)
		test.StrContains(t, err.Error(), "rendering test config")
	})
}
