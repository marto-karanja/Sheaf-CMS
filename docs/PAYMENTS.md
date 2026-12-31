# Payments and orders

Sheaf's shop core owns the order, the amount and the paid/unpaid state. A payment
provider only starts a payment and reports what happened; the core checks the report
before it believes it.

## How a payment is accepted

1. `StartPayment` creates a payment row, then asks the provider to start it.
2. The provider answers with a redirect URL (cards), instructions (phone prompt,
   bank transfer) or both.
3. The provider calls `POST /_shop/notify/<provider-id>` on the site's own domain.
4. The provider authenticates the request (signature or shared secret). The core then
   asks the provider for the payment's status when the provider has a status API;
   otherwise it uses the status inside the signed notification.
5. The order becomes paid only if the amount and currency equal what was asked.
   Repeat deliveries are ignored (each event id is stored once). A paid payment is
   never undone by a late "failed". Money for a cancelled or already-paid order is
   flagged for a refund instead of changing the order.
6. `sheaf shop reconcile SITE` asks providers about payments still open after two
   minutes, and cancels orders nobody paid for in time. Run it from cron.

Order status: `pending → paid → ordered → shipped → delivered`, with `cancelled`
(from pending) and `refunded` (from any paid state).

## Setting a provider up

```
export SHEAF_SECRET_KEY=$(openssl rand -hex 32)     # keep it outside the data directory
sheaf shop kinds
sheaf shop provider add SITE --id bank --kind manual --label "Bank transfer" \
      --set "instructions=Send {amount} to account 0123 quoting {reference}."
```

Credentials are encrypted with `SHEAF_SECRET_KEY` (AES-256-GCM). Without the key,
kinds that hold secrets are refused. Losing the key means re-entering credentials.

## Writing a provider kind

Implement `shop.Provider` (`Capabilities`, `Start`, `ParseNotification`, `Status`,
`Refund`) and register a `shop.Kind` with its settings from `init()`. See
`internal/shop/kinds.go` for the manual and test providers, and `shop_test.go` for a
provider with a status API. Rules for providers:

- Authenticate every notification; return an error for anything you cannot verify.
- Amounts are integers in the currency's smallest unit.
- Never mark anything paid yourself: return a `PaymentStatus` and let the core decide.
