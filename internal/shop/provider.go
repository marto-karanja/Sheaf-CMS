package shop

import (
	"context"
	"net/http"
	"sort"
	"time"
)

// Flow is how a customer pays with a provider.
type Flow string

const (
	FlowRedirect Flow = "redirect" // sent to the provider's hosted page (cards)
	FlowPush     Flow = "push"     // a prompt on the customer's phone (mobile money)
	FlowOffline  Flow = "offline"  // paid outside the system (bank transfer, cash on delivery)
)

// Capabilities say where and how a provider can be used.
type Capabilities struct {
	Flow       Flow
	Currencies []string // empty: any
	Countries  []string // ISO alpha-2 of the customer; empty: any
	StatusAPI  bool     // Status asks the provider; otherwise signed notifications carry the status
	Refunds    bool     // Refund pays money back through the provider
}

// PaymentRequest is what a provider needs to start a payment. The amount is
// in the currency's smallest unit.
type PaymentRequest struct {
	PaymentID   int64
	Reference   string // our reference, shown to the customer, e.g. "SH-1001-1"
	OrderNumber int64
	Amount      int64
	Currency    string
	Description string
	Email       string
	Phone       string
	ReturnURL   string // where the customer lands afterwards (never proof of payment)
	CancelURL   string
	NotifyURL   string // where the provider reports the result
}

// StartResult is what the customer should do next.
type StartResult struct {
	Ref          string // the provider's id for this payment (empty for offline ways)
	RedirectURL  string // FlowRedirect
	Instructions string // FlowPush and FlowOffline: text for the customer
	State        PaymentState
}

// PaymentStatus is the provider's statement about one payment.
type PaymentStatus struct {
	Ref      string
	State    PaymentState
	Amount   int64
	Currency string
}

// Notification is one verified message from a provider.
type Notification struct {
	EventID string         // unique per message, so repeats are ignored
	Ref     string         // the payment it is about
	Status  *PaymentStatus // set by providers without a status API
}

// Provider is one way to take money. Implementations hold no order logic:
// the core decides what a result means.
type Provider interface {
	Capabilities() Capabilities
	// Start begins a payment.
	Start(ctx context.Context, req PaymentRequest) (*StartResult, error)
	// ParseNotification checks a request really came from the provider (a
	// signature or a shared secret) and returns what it reports. It must
	// return an error for anything it cannot authenticate.
	ParseNotification(r *http.Request, body []byte) ([]Notification, error)
	// Status asks the provider what happened to a payment. Providers with
	// StatusAPI false return ErrNotSupported.
	Status(ctx context.Context, ref string) (*PaymentStatus, error)
	// Refund pays money back. Providers with Refunds false return ErrNotSupported.
	Refund(ctx context.Context, ref string, amount int64, currency, reason string) error
}

// Field describes one setting of a provider kind.
type Field struct {
	Key      string
	Label    string
	Secret   bool // stored sealed, never shown again
	Required bool
	Help     string
}

// Env is what a provider may use from the host.
type Env struct {
	HTTP *http.Client
	Now  func() time.Time
}

// Kind is a type of provider: a gateway or bank, or an offline method. A
// site configures any number of providers of each kind.
type Kind struct {
	Name   string
	Title  string
	Fields []Field
	// DevOnly kinds (the test provider) are refused unless the host allows them.
	DevOnly bool
	New     func(cfg map[string]string, env Env) (Provider, error)
}

// HasSecrets reports whether any field is secret.
func (k *Kind) HasSecrets() bool {
	for _, f := range k.Fields {
		if f.Secret {
			return true
		}
	}
	return false
}

var kinds = map[string]*Kind{}

// RegisterKind makes a kind available. Gateway adapters call it from init.
func RegisterKind(k *Kind) {
	if k == nil || k.Name == "" || k.New == nil {
		panic("shop: invalid provider kind")
	}
	kinds[k.Name] = k
}

// LookupKind returns a registered kind.
func LookupKind(name string) (*Kind, bool) { k, ok := kinds[name]; return k, ok }

// Kinds lists the registered kinds by name.
func Kinds() []*Kind {
	out := make([]*Kind, 0, len(kinds))
	for _, k := range kinds {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
