package shop

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

func init() {
	RegisterKind(&Kind{
		Name:  "manual",
		Title: "Manual payment (bank transfer, cash on delivery, pay by phone)",
		Fields: []Field{
			{Key: "instructions", Label: "What the customer should do", Required: true,
				Help: "Shown after checkout. {reference} is replaced by the order reference."},
			{Key: "currencies", Label: "Currencies (comma separated; empty for any)"},
			{Key: "countries", Label: "Customer countries (comma separated ISO codes; empty for any)"},
		},
		New: newManual,
	})
	RegisterKind(&Kind{
		Name:    "test",
		Title:   "Test provider (development only)",
		DevOnly: true,
		Fields: []Field{
			{Key: "secret", Label: "Signing secret", Secret: true, Required: true},
		},
		New: newTestProvider,
	})
}

func splitList(s string, upper bool) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if upper {
			p = strings.ToUpper(p)
		}
		out = append(out, p)
	}
	return out
}

// manual is an offline way to pay. An admin marks the order paid once the
// money has arrived.
type manual struct {
	instructions string
	caps         Capabilities
}

func newManual(cfg map[string]string, _ Env) (Provider, error) {
	if strings.TrimSpace(cfg["instructions"]) == "" {
		return nil, invalid("instructions are required")
	}
	return &manual{instructions: cfg["instructions"], caps: Capabilities{
		Flow: FlowOffline, Currencies: splitList(cfg["currencies"], true), Countries: splitList(cfg["countries"], true),
	}}, nil
}

func (m *manual) Capabilities() Capabilities { return m.caps }

func (m *manual) Start(_ context.Context, req PaymentRequest) (*StartResult, error) {
	text := strings.ReplaceAll(m.instructions, "{reference}", req.Reference)
	text = strings.ReplaceAll(text, "{amount}", FormatMoney(req.Amount, req.Currency))
	return &StartResult{Instructions: text, State: PayPending}, nil
}

func (m *manual) ParseNotification(*http.Request, []byte) ([]Notification, error) {
	return nil, ErrNotSupported
}
func (m *manual) Status(context.Context, string) (*PaymentStatus, error) { return nil, ErrNotSupported }
func (m *manual) Refund(context.Context, string, int64, string, string) error {
	return ErrNotSupported
}

// testProvider is a stand-in gateway for development and tests. Its
// notifications are signed with a shared secret and carry the status.
type testProvider struct{ secret string }

func newTestProvider(cfg map[string]string, _ Env) (Provider, error) {
	if len(cfg["secret"]) < 8 {
		return nil, invalid("the test provider needs a secret of at least 8 characters")
	}
	return &testProvider{secret: cfg["secret"]}, nil
}

// TestSignature signs a test-provider notification body.
func TestSignature(secret string, body []byte) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(body)
	return hex.EncodeToString(m.Sum(nil))
}

func (t *testProvider) Capabilities() Capabilities {
	return Capabilities{Flow: FlowRedirect, Refunds: true}
}

func (t *testProvider) Start(_ context.Context, req PaymentRequest) (*StartResult, error) {
	b := make([]byte, 8)
	rand.Read(b)
	ref := "tst_" + hex.EncodeToString(b)
	return &StartResult{Ref: ref, RedirectURL: req.ReturnURL + "?test_ref=" + ref, State: PayPending}, nil
}

func (t *testProvider) ParseNotification(r *http.Request, body []byte) ([]Notification, error) {
	got, _ := hex.DecodeString(r.Header.Get("X-Test-Signature"))
	want, _ := hex.DecodeString(TestSignature(t.secret, body))
	if len(got) == 0 || subtle.ConstantTimeCompare(got, want) != 1 {
		return nil, fmt.Errorf("bad signature")
	}
	var m struct {
		ID       string `json:"id"`
		Ref      string `json:"ref"`
		State    string `json:"state"`
		Amount   int64  `json:"amount"`
		Currency string `json:"currency"`
	}
	if err := json.Unmarshal(body, &m); err != nil || m.ID == "" || m.Ref == "" {
		return nil, fmt.Errorf("malformed notification")
	}
	return []Notification{{EventID: m.ID, Ref: m.Ref, Status: &PaymentStatus{
		Ref: m.Ref, State: PaymentState(m.State), Amount: m.Amount, Currency: m.Currency}}}, nil
}

func (t *testProvider) Status(context.Context, string) (*PaymentStatus, error) {
	return nil, ErrNotSupported
}

func (t *testProvider) Refund(context.Context, string, int64, string, string) error { return nil }
