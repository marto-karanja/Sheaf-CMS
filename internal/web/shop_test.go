package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/marto-karanja/sheaf-cms/internal/shop"
)

// TestShopNotificationOverHTTP follows a payment from order to paid status
// through the public routes a provider and a customer would use.
func TestShopNotificationOverHTTP(t *testing.T) {
	reg, st, h := setup(t)
	ctx := context.Background()
	st.Shop.AllowTest = true
	sealer, _ := shop.NewSealer(strings.Repeat("ab", 32))
	st.Shop.Sealer = sealer
	if err := st.Shop.SaveProvider(ctx, shop.ProviderConfig{ID: "t", Kind: "test", Label: "Test card", Enabled: true,
		Config: map[string]string{"secret": "route-test-secret"}}); err != nil {
		t.Fatal(err)
	}
	o, err := st.Shop.CreateOrder(ctx, shop.NewOrder{Currency: "KES", Email: "a@b.co",
		Items: []shop.NewItem{{Name: "Scarf", Qty: 1, UnitPrice: 250000}}})
	if err != nil {
		t.Fatal(err)
	}
	p, err := st.Shop.StartPayment(ctx, o.ID, "t", shop.Links{Base: "https://demo.test"})
	if err != nil {
		t.Fatal(err)
	}

	post := func(host, sig, evt string) int {
		b, _ := json.Marshal(map[string]any{"id": evt, "ref": p.Ref, "state": "succeeded", "amount": o.Total, "currency": "KES"})
		req := httptest.NewRequest("POST", "/_shop/notify/t", bytes.NewReader(b))
		req.Host = host
		if sig == "" {
			sig = shop.TestSignature("route-test-secret", b)
		}
		req.Header.Set("X-Test-Signature", sig)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	if code := post("demo.test", "00", "e0"); code != 400 {
		t.Errorf("bad signature: %d", code)
	}
	if code := post("unknown.test", "", "e1"); code != 404 {
		t.Errorf("unknown site: %d", code)
	}
	status := func() map[string]any {
		r := get(t, h, "demo.test", shop.StatusPath+o.Token+"/")
		if r.StatusCode != 200 || r.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("status route: %d %v", r.StatusCode, r.Header)
		}
		var m map[string]any
		json.Unmarshal([]byte(body(t, r)), &m)
		return m
	}
	if m := status(); m["status"] != "pending" {
		t.Errorf("before: %v", m)
	}
	if code := post("demo.test", "", "e2"); code != 200 {
		t.Fatalf("signed notification: %d", code)
	}
	if m := status(); m["status"] != "paid" {
		t.Errorf("after: %v", m)
	}
	if r := get(t, h, "demo.test", shop.StatusPath+strings.Repeat("0", 32)+"/"); r.StatusCode != 404 {
		t.Errorf("unknown order: %d", r.StatusCode)
	}
	if r := get(t, h, "demo.test", shop.NotifyPath+"t"); r.StatusCode != 405 {
		t.Errorf("GET on the notify route: %d", r.StatusCode)
	}
	_ = reg
}
