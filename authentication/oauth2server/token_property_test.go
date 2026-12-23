package oauth2server_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/primandproper/primitives-go/v3/authentication/oauth2server"
	"github.com/primandproper/primitives-go/v3/authentication/oauth2server/memory"
	loggingnoop "github.com/primandproper/primitives-go/v3/observability/logging/noop"
	tracingnoop "github.com/primandproper/primitives-go/v3/observability/tracing/noop"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"pgregory.net/rapid"
)

// modelClient is one registration the machine authenticates as.
type modelClient struct {
	id     string
	secret string
}

// modelCode is one authorization code the machine holds, and what the model
// knows about it.
type modelCode struct {
	value string

	// family is learned at the code's one successful redemption: the server
	// mints it at /authorize and never says, so the model reads it off the
	// access token the redemption issued.
	family string

	client int

	// spent is whether the code has been redeemed, or forfeited by a request
	// that was not entitled to it.
	spent bool
}

// modelRefresh is one refresh token the machine has been issued.
type modelRefresh struct {
	value  string
	family string
	client int
	used   bool
}

// modelAccess is one access token the machine has been issued.
type modelAccess struct {
	value   string
	family  string
	revoked bool
}

// tokenMachine drives a Server over a memory store with every operation a
// client or an attacker can make against the token endpoints — redeem, replay,
// rotate, replay a rotation, race two rotations, redeem as the wrong client,
// revoke — and checks the model's answer to the one question that matters
// after each: is any token in a revoked family still usable?
type tokenMachine struct {
	store   oauth2server.Store
	handler http.Handler

	server   *oauth2server.Server
	revoked  map[string]bool
	accepted map[string]bool

	clients []modelClient
	codes   []*modelCode
	refresh []*modelRefresh
	access  []*modelAccess
}

// serve sends one request straight to the handler.
func (m *tokenMachine) serve(method, target, contentType string, body io.Reader) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(context.Background(), method, target, body)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}

	rec := httptest.NewRecorder()
	m.handler.ServeHTTP(rec, req)

	return rec
}

// token posts a token request as client, decoding whatever comes back.
func (m *tokenMachine) token(client modelClient, form url.Values) (int, tokenResponse) {
	form.Set("client_id", client.id)
	form.Set("client_secret", client.secret)

	rec := m.serve(http.MethodPost, oauth2server.PathToken, formContentType, strings.NewReader(form.Encode()))

	var out tokenResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &out)

	return rec.Code, out
}

// accept records a 200 for credential, failing if it is the second: a code or
// a refresh token is good for one exchange, whatever else happened.
func (m *tokenMachine) accept(t *rapid.T, credential string) {
	must.False(t, m.accepted[credential], must.Sprint("a credential was exchanged twice"))
	m.accepted[credential] = true
}

// discover reads the family a freshly redeemed code minted off the access token
// it issued, which is the only place the server says.
func (m *tokenMachine) discover(t *rapid.T, out *tokenResponse) string {
	issued, err := m.server.Authenticate(t.Context(), out.AccessToken)
	must.NoError(t, err)

	return issued.FamilyID
}

// learn adds a freshly issued pair in family to the model.
func (m *tokenMachine) learn(client int, family string, out *tokenResponse) {
	m.access = append(m.access, &modelAccess{value: out.AccessToken, family: family})
	m.refresh = append(m.refresh, &modelRefresh{value: out.RefreshToken, family: family, client: client})
}

func (m *tokenMachine) refreshForm(token *modelRefresh) url.Values {
	return url.Values{
		"grant_type":    {oauth2server.GrantTypeRefreshToken},
		"refresh_token": {token.value},
	}
}

func (m *tokenMachine) codeForm(code *modelCode) url.Values {
	return url.Values{
		"grant_type":    {oauth2server.GrantTypeAuthorizationCode},
		"code":          {code.value},
		"redirect_uri":  {testRedirectURI},
		"code_verifier": {testVerifier},
	}
}

// Authorize has a client sign a user in and holds on to the code.
func (m *tokenMachine) Authorize(t *rapid.T) {
	client := rapid.IntRange(0, len(m.clients)-1).Draw(t, "client")

	target := oauth2server.PathAuthorize + "?" + authorizeParams(m.clients[client].id).Encode()
	rec := m.serve(http.MethodPost, target, formContentType, strings.NewReader(login().Encode()))
	must.EqOp(t, http.StatusFound, rec.Code)

	location, err := url.Parse(rec.Header().Get("Location"))
	must.NoError(t, err)

	value := location.Query().Get("code")
	must.NotEq(t, "", value)

	m.codes = append(m.codes, &modelCode{value: value, client: client})
}

// Redeem presents a code as the client it was issued to — the first time a
// redemption, every time after a replay.
func (m *tokenMachine) Redeem(t *rapid.T) {
	if len(m.codes) == 0 {
		t.Skip("no codes issued yet")
	}

	code := m.codes[rapid.IntRange(0, len(m.codes)-1).Draw(t, "code")]

	status, out := m.token(m.clients[code.client], m.codeForm(code))

	if code.spent {
		// A replay: refused, and whatever the code minted goes with it.
		test.EqOp(t, http.StatusBadRequest, status)

		if code.family != "" {
			m.revoked[code.family] = true
		}

		return
	}

	must.EqOp(t, http.StatusOK, status, must.Sprintf("redeeming a fresh code: %s", out.Error))
	m.accept(t, code.value)

	code.spent = true
	code.family = m.discover(t, &out)
	m.learn(code.client, code.family, &out)
}

// RedeemAsAnotherClient presents a code as a client it was not issued to,
// which is refused and spends the code.
func (m *tokenMachine) RedeemAsAnotherClient(t *rapid.T) {
	if len(m.codes) == 0 {
		t.Skip("no codes issued yet")
	}

	code := m.codes[rapid.IntRange(0, len(m.codes)-1).Draw(t, "code")]
	other := (code.client + 1) % len(m.clients)

	status, _ := m.token(m.clients[other], m.codeForm(code))
	test.EqOp(t, http.StatusBadRequest, status)

	// A code already spent is a replay whichever client presents it.
	if code.spent && code.family != "" {
		m.revoked[code.family] = true
	}

	code.spent = true
}

// Rotate presents a refresh token — the first time a rotation, every time
// after a replay.
func (m *tokenMachine) Rotate(t *rapid.T) {
	if len(m.refresh) == 0 {
		t.Skip("no refresh tokens issued yet")
	}

	token := m.refresh[rapid.IntRange(0, len(m.refresh)-1).Draw(t, "refresh")]

	status, out := m.token(m.clients[token.client], m.refreshForm(token))

	switch {
	case m.revoked[token.family]:
		test.EqOp(t, http.StatusBadRequest, status)
	case token.used:
		test.EqOp(t, http.StatusBadRequest, status)
		m.revoked[token.family] = true
	default:
		must.EqOp(t, http.StatusOK, status, must.Sprintf("rotating a fresh token: %s", out.Error))
		m.accept(t, token.value)

		token.used = true

		// A rotation stays in its family; the server says so through the
		// token it issued.
		test.EqOp(t, token.family, m.discover(t, &out))
		m.learn(token.client, token.family, &out)
	}
}

// RotateConcurrently presents one refresh token twice at once: the race #109
// was about.
func (m *tokenMachine) RotateConcurrently(t *rapid.T) {
	if len(m.refresh) == 0 {
		t.Skip("no refresh tokens issued yet")
	}

	token := m.refresh[rapid.IntRange(0, len(m.refresh)-1).Draw(t, "refresh")]

	var (
		wg       sync.WaitGroup
		statuses [2]int
		outs     [2]tokenResponse
	)

	for i := range 2 {
		wg.Go(func() {
			statuses[i], outs[i] = m.token(m.clients[token.client], m.refreshForm(token))
		})
	}

	wg.Wait()

	if m.revoked[token.family] || token.used {
		test.EqOp(t, http.StatusBadRequest, statuses[0])
		test.EqOp(t, http.StatusBadRequest, statuses[1])

		m.revoked[token.family] = true

		return
	}

	// Exactly one of the two is the rotation and the other its replay, which
	// revokes the family — including whatever the winner was just issued.
	winners := 0

	for i := range 2 {
		if statuses[i] == http.StatusOK {
			winners++

			m.accept(t, token.value)

			// Not read back through Authenticate: by now the loser's replay
			// has revoked the family, which is the point. Check finds out.
			m.learn(token.client, token.family, &outs[i])
		} else {
			test.EqOp(t, http.StatusBadRequest, statuses[i])
		}
	}

	must.EqOp(t, 1, winners)

	token.used = true
	m.revoked[token.family] = true
}

// RevokeRefresh signs out with a refresh token, which ends its family.
func (m *tokenMachine) RevokeRefresh(t *rapid.T) {
	if len(m.refresh) == 0 {
		t.Skip("no refresh tokens issued yet")
	}

	token := m.refresh[rapid.IntRange(0, len(m.refresh)-1).Draw(t, "refresh")]
	client := m.clients[token.client]

	form := url.Values{
		"token": {token.value}, "token_type_hint": {"refresh_token"},
		"client_id": {client.id}, "client_secret": {client.secret},
	}

	rec := m.serve(http.MethodPost, oauth2server.PathRevoke, formContentType, strings.NewReader(form.Encode()))
	test.EqOp(t, http.StatusOK, rec.Code)

	m.revoked[token.family] = true
}

// RevokeAccess revokes one access token, which ends that token alone.
func (m *tokenMachine) RevokeAccess(t *rapid.T) {
	if len(m.access) == 0 {
		t.Skip("no access tokens issued yet")
	}

	token := m.access[rapid.IntRange(0, len(m.access)-1).Draw(t, "access")]

	// Revoked as the client that holds it, which is the only one /revoke
	// lets end it. Every access token here shares a family with a refresh
	// token, and that one names the client.
	client := 0

	for _, r := range m.refresh {
		if r.family == token.family {
			client = r.client

			break
		}
	}

	form := url.Values{
		"token": {token.value}, "token_type_hint": {"access_token"},
		"client_id": {m.clients[client].id}, "client_secret": {m.clients[client].secret},
	}

	rec := m.serve(http.MethodPost, oauth2server.PathRevoke, formContentType, strings.NewReader(form.Encode()))
	test.EqOp(t, http.StatusOK, rec.Code)

	token.revoked = true
}

// Check is the property: no token in a family the model says is over is
// usable, and every token in a family it says is live still is.
func (m *tokenMachine) Check(t *rapid.T) {
	for _, token := range m.access {
		_, err := m.server.Authenticate(t.Context(), token.value)

		if m.revoked[token.family] || token.revoked {
			test.ErrorIs(t, err, oauth2server.ErrNotFound, test.Sprintf("access token in family %s", token.family))
		} else {
			test.NoError(t, err, test.Sprintf("access token in live family %s", token.family))
		}
	}

	// Read rather than rotated, so the check does not change the state it is
	// checking. A redeemed token still reads; a revoked one does not.
	for _, token := range m.refresh {
		_, err := m.store.GetRefreshToken(t.Context(), oauth2server.Hash(token.value))

		if m.revoked[token.family] {
			test.ErrorIs(t, err, oauth2server.ErrNotFound, test.Sprintf("refresh token in family %s", token.family))
		} else {
			test.NoError(t, err, test.Sprintf("refresh token in live family %s", token.family))
		}
	}
}

// TestProperty_TokenRotation_NoUsableTokenInARevokedFamily runs random
// sequences of redemptions, replays, rotations, concurrent rotations,
// wrong-client redemptions and revocations against a server over the memory
// store, and fails on the first operation after which a token in a revoked
// family is still usable — or a credential has been exchanged twice.
func TestProperty_TokenRotation_NoUsableTokenInARevokedFamily(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		// One clock for both halves, never moved: nothing expires, so every
		// refusal the model predicts is the protocol's and not a deadline's.
		clk := newSteppableClock()
		store := memory.NewStore(memory.WithClock(clk.clk()))

		server, err := oauth2server.NewServer(testIssuer, store, &passwordAuthenticator{},
			oauth2server.WithClock(clk.clk()),
			oauth2server.WithLogger(loggingnoop.NewLogger()),
			oauth2server.WithTracerProvider(tracingnoop.NewTracerProvider()))
		must.NoError(t, err)

		m := &tokenMachine{
			server:   server,
			store:    store,
			handler:  server.Handler(),
			revoked:  map[string]bool{},
			accepted: map[string]bool{},
		}

		// Two clients, so a code can be presented by the wrong one.
		for range 2 {
			body := `{"client_name":"Property Client","redirect_uris":["` + testRedirectURI + `"]}`
			rec := m.serve(http.MethodPost, oauth2server.PathRegister, "application/json", strings.NewReader(body))
			must.EqOp(t, http.StatusCreated, rec.Code)

			var reg oauth2server.RegistrationResponse
			must.NoError(t, json.Unmarshal(rec.Body.Bytes(), &reg))

			m.clients = append(m.clients, modelClient{id: reg.ClientID, secret: reg.ClientSecret})
		}

		t.Repeat(rapid.StateMachineActions(m))
	})
}
