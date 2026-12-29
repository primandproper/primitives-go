package routing_test

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"runtime/debug"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/routing"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

type (
	selfEmbedding struct {
		*selfEmbedding
		Name string `json:"name"`
	}

	// SelfEmbeddingTagged gives the embedded field a JSON name, which the
	// reflector's search for embedded slices and maps does not regard.
	SelfEmbeddingTagged struct {
		*SelfEmbeddingTagged `json:"self"`
		Name                 string `json:"name"`
	}

	mutualFirst struct {
		*mutualSecond
		First string `json:"first"`
	}

	mutualSecond struct {
		*mutualFirst
		Second string `json:"second"`
	}

	embedsSelfEmbedding struct {
		selfEmbedding
		Other string `json:"other"`
	}

	namesSelfEmbedding struct {
		Items map[string][]*selfEmbedding `json:"items"`
	}

	ignoresSelfEmbedding struct {
		Ignored  *selfEmbedding `json:"-"`
		Untagged *selfEmbedding
		Name     string `json:"name"`
	}

	sharedEmbed struct {
		Shared string `json:"shared"`
	}

	leftEmbed struct {
		sharedEmbed
		Left string `json:"left"`
	}

	rightEmbed struct {
		sharedEmbed
		Right string `json:"right"`
	}

	embedsTwice struct {
		leftEmbed
		rightEmbed
	}

	plainBody struct {
		Name string `json:"name"`
	}

	treeNode struct {
		Parent   *treeNode            `json:"parent,omitempty"`
		ByName   map[string]*treeNode `json:"byName,omitempty"`
		Name     string               `json:"name"`
		Children []*treeNode          `json:"children,omitempty"`
	}

	treeNodeInput struct {
		ID string `path:"id"`
		treeNode
	}
)

func registerPost[In, Out any](opts ...routing.Option) func(*routing.Router) {
	return func(r *routing.Router) {
		routing.Post(r, "/a", func(context.Context, In) (Out, error) {
			var out Out

			return out, nil
		}, opts...)
	}
}

// selfEmbeddingCaseEnv names the case a subprocess of
// TestRegister_SelfEmbedding is to register.
const selfEmbeddingCaseEnv = "ROUTING_TEST_SELF_EMBEDDING_CASE"

// TestRegister_SelfEmbedding registers each case in a subprocess with a small
// stack, because what it guards against is a stack overflow. That cannot be
// recovered, and with the default limit it uses gigabytes before it happens.
func TestRegister_SelfEmbedding(T *testing.T) {
	T.Parallel()

	const registered = "registered"

	cases := map[string]struct {
		register func(*routing.Router)
		want     string
	}{
		"input": {
			register: registerPost[*selfEmbedding, *plainBody](),
			want:     "routing: input type *routing_test.selfEmbedding cannot be used, because routing_test.selfEmbedding embeds itself",
		},
		"inputs that embed each other": {
			register: registerPost[*mutualFirst, *plainBody](),
			want:     "routing: input type *routing_test.mutualFirst cannot be used, because routing_test.mutualFirst embeds itself",
		},
		"input behind an embedded type": {
			register: registerPost[embedsSelfEmbedding, *plainBody](),
			want:     "routing: input type routing_test.embedsSelfEmbedding cannot be used, because routing_test.selfEmbedding embeds itself",
		},
		"input behind a named field": {
			register: registerPost[namesSelfEmbedding, *plainBody](),
			want:     "routing: input type routing_test.namesSelfEmbedding cannot be used, because routing_test.selfEmbedding embeds itself",
		},
		"output": {
			register: registerPost[plainBody, *selfEmbedding](),
			want:     "routing: output type *routing_test.selfEmbedding cannot be used, because routing_test.selfEmbedding embeds itself",
		},
		"output without an envelope": {
			register: registerPost[plainBody, *selfEmbedding](routing.WithEnvelope(false)),
			want:     "routing: output type *routing_test.selfEmbedding cannot be used, because routing_test.selfEmbedding embeds itself",
		},
		"output with a tagged embed": {
			register: registerPost[plainBody, SelfEmbeddingTagged](),
			want:     "routing: output type routing_test.SelfEmbeddingTagged cannot be used, because routing_test.SelfEmbeddingTagged embeds itself",
		},
		"output behind a named field": {
			register: registerPost[plainBody, namesSelfEmbedding](),
			want:     "routing: output type routing_test.namesSelfEmbedding cannot be used, because routing_test.selfEmbedding embeds itself",
		},
		"output in a Result": {
			register: registerPost[plainBody, routing.Result[mutualSecond]](),
			want: "routing: output type routing.Result[github.com/primandproper/primitives-go/v3/routing_test.mutualSecond] cannot be used, " +
				"because routing_test.mutualSecond embeds itself",
		},
		"additional response": {
			register: registerPost[plainBody, plainBody](
				routing.WithAdditionalResponse(http.StatusConflict, new(selfEmbedding), "conflict"),
			),
			want: "routing: additional response type *routing_test.selfEmbedding cannot be used, because routing_test.selfEmbedding embeds itself",
		},
		"additional response without a body": {
			register: registerPost[plainBody, plainBody](routing.WithAdditionalResponse(http.StatusConflict, nil, "conflict")),
			want:     registered,
		},
		"a type embedded in two branches": {
			register: registerPost[embedsTwice, embedsTwice](),
			want:     registered,
		},
		"a field left out of the document": {
			register: registerPost[ignoresSelfEmbedding, ignoresSelfEmbedding](),
			want:     registered,
		},
		"a type that names itself": {
			register: registerPost[treeNode, treeNode](),
			want:     registered,
		},
	}

	if name := os.Getenv(selfEmbeddingCaseEnv); name != "" {
		debug.SetMaxStack(16 << 20)

		result := func() (result string) {
			defer func() {
				if p := recover(); p != nil {
					result = fmt.Sprint(p)
				}
			}()

			r := buildTestRouter(T)
			cases[name].register(r)
			must.NoError(T, r.Err())

			return registered
		}()

		must.EqOp(T, cases[name].want, result)

		return
	}

	executable, err := os.Executable()
	must.NoError(T, err)

	for name := range cases {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()

			cmd := exec.CommandContext(ctx, executable, "-test.run=^TestRegister_SelfEmbedding$")
			cmd.Env = append(os.Environ(), selfEmbeddingCaseEnv+"="+name)

			// A stack overflow prints every frame it can, so keep the start.
			out, runErr := cmd.CombinedOutput()
			must.NoError(t, runErr, must.Sprintf("%s", out[:min(len(out), 2048)]))
		})
	}
}

func TestRegister_RecursiveThroughNamedField(T *testing.T) {
	T.Parallel()

	const tree = `{"name":"root","parent":{"name":"up"},"byName":{"x":{"name":"x"}},"children":[{"name":"a","children":[{"name":"b"}]}]}`

	T.Run("decoded into the input", func(t *testing.T) {
		t.Parallel()

		r := buildTestRouter(t, routing.WithDefaultEnvelope(false))
		routing.Post(r, "/trees", func(_ context.Context, in *treeNode) (*treeNode, error) { return in, nil })
		must.NoError(t, r.Err())

		rec := doRequest(t, r, http.MethodPost, "/trees", tree)
		must.EqOp(t, http.StatusCreated, rec.Code)
		test.EqJSON(t, tree, rec.Body.String())
	})

	T.Run("decoded beside a parameter", func(t *testing.T) {
		t.Parallel()

		r := buildTestRouter(t, routing.WithDefaultEnvelope(false))
		routing.Put(r, "/trees/{id}", func(_ context.Context, in treeNodeInput) (treeNode, error) {
			test.EqOp(t, "7", in.ID)

			return in.treeNode, nil
		})
		must.NoError(t, r.Err())

		rec := doRequest(t, r, http.MethodPut, "/trees/7", tree)
		must.EqOp(t, http.StatusOK, rec.Code)
		test.EqJSON(t, tree, rec.Body.String())
	})
}
