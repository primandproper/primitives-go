package http_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/primandproper/primitives-go/v3/cryptography/requestsigning"
	requestsigninghttp "github.com/primandproper/primitives-go/v3/cryptography/requestsigning/http"
)

// The middleware is the inbound half of httpclient.WithRequestSigning: one
// verifier, one key source, and no handler that has to remember to check
// anything.
func ExampleNewMiddleware() {
	// In a real service this comes from secrets, via
	// requestsigning.NewSecretKeySource.
	keys := requestsigning.StaticKeyring(requestsigning.Keyring{Current: []byte("the shared key")})

	verifier, err := requestsigning.NewVerifier(keys)
	if err != nil {
		panic(err)
	}

	mw, err := requestsigninghttp.NewMiddleware(verifier)
	if err != nil {
		panic(err)
	}

	// The handler reads the verified bytes, not the socket. It has no signature
	// checking of its own, which is the point.
	handler := mw(http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
		body, readErr := io.ReadAll(req.Body)
		if readErr != nil {
			res.WriteHeader(http.StatusBadRequest)

			return
		}

		fmt.Println("handled:", string(body))
		res.WriteHeader(http.StatusNoContent)
	}))

	server := httptest.NewServer(handler)
	defer server.Close()

	payload := `{"id":"order-7"}`

	// Most callers sign through httpclient.WithRequestSigning rather than
	// holding a signer themselves.
	signer, err := requestsigning.NewSigner(keys)
	if err != nil {
		panic(err)
	}

	fmt.Println("signed:  ", post(server.URL, payload, signer))
	fmt.Println("unsigned:", post(server.URL, payload, nil))

	// Output:
	// handled: {"id":"order-7"}
	// signed:   204
	// unsigned: 401
}

// post sends payload, signed when there is a signer, and reports the status.
func post(url, payload string, signer requestsigning.Signer) int {
	req, err := http.NewRequestWithContext(context.Background(),
		http.MethodPost, url, strings.NewReader(payload))
	if err != nil {
		panic(err)
	}

	if signer != nil {
		if err = signer.SignRequest(context.Background(), req); err != nil {
			panic(err)
		}
	}

	res, err := http.DefaultClient.Do(req)
	if err != nil {
		panic(err)
	}
	defer func() { _ = res.Body.Close() }()

	return res.StatusCode
}
