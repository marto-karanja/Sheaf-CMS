package shop

import (
	"encoding/json"
	"net/http"
	"strings"
)

// ServeNotify answers a provider's callback.
func (s *Service) ServeNotify(w http.ResponseWriter, r *http.Request, providerID string) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	code := s.HandleNotification(r.Context(), providerID, r)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	if code == http.StatusOK {
		w.Write([]byte("ok"))
	}
}

// StatusPath is where a customer's order status is served as JSON.
const StatusPath = "/_shop/order/"

// ServeOrderStatus answers with the customer's view of an order. The
// unguessable token is the credential, so the page is never cached.
func (s *Service) ServeOrderStatus(w http.ResponseWriter, r *http.Request) {
	token := strings.Trim(strings.TrimPrefix(r.URL.Path, StatusPath), "/")
	o, err := s.OrderByToken(r.Context(), token)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Robots-Tag", "noindex")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(o.Public())
}
