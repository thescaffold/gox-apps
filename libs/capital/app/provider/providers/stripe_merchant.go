package providers

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	capitalpayment "github.com/thescaffold/gox-apps/libs/capital/app/payment"
)

// Stripe as a payment.Merchant: a Checkout session the browser finishes with Stripe.js. With an
// account the charge is a direct one, made on the merchant's connected account (Stripe-Account):
// the merchant is the seller, the money is never in the host's balance, and the host's fee is an
// application fee. The browser then needs Stripe(publicKey, {stripeAccount}).

var _ capitalpayment.MerchantAccounts = (*Stripe)(nil)

func (s *Stripe) OpenPurchase(in capitalpayment.Purchase) (*capitalpayment.OpenedPurchase, error) {
	form := url.Values{}
	form.Set("mode", "payment")
	form.Set("ui_mode", "custom")
	form.Set("client_reference_id", in.Reference)
	if in.Email != "" {
		form.Set("customer_email", in.Email)
	}
	for i, c := range in.Channels {
		form.Set(fmt.Sprintf("payment_method_types[%d]", i), c)
	}
	if in.ReturnURL != "" {
		form.Set("return_url", in.ReturnURL)
	}
	if !in.Expires.IsZero() {
		form.Set("expires_at", strconv.FormatInt(in.Expires.Unix(), 10))
	}
	form.Set("adaptive_pricing[enabled]", "false") // the price is the one the host showed
	form.Set("line_items[0][price_data][currency]", strings.ToLower(in.Currency))
	form.Set("line_items[0][price_data][product_data][name]", orStr(in.Description, in.Reference))
	form.Set("line_items[0][price_data][unit_amount]", strconv.FormatInt(in.Amount, 10))
	form.Set("line_items[0][quantity]", "1")
	if in.Description != "" {
		form.Set("payment_intent_data[description]", in.Description)
	}
	meta := map[string]string{}
	for k, v := range in.Meta {
		meta[k] = v
	}
	meta[capitalpayment.MetaProduct] = orStr(capitalpayment.ProductTag(in.Product), in.Product)
	meta["reference"], meta["workspaceId"], meta["userId"] = in.Reference, in.Workspace, in.User
	for k, v := range meta {
		form.Set("metadata["+k+"]", v)
		form.Set("payment_intent_data[metadata]["+k+"]", v)
	}
	if in.Account != "" {
		if in.Fee < 0 || in.Fee >= in.Amount {
			return nil, &capitalpayment.ProviderError{Provider: "stripe", Op: "init", StatusCode: http.StatusBadRequest, Code: capitalpayment.CodeInvalidRequest,
				Message: fmt.Sprintf("a fee of %d on %d", in.Fee, in.Amount)}
		}
		if in.Fee > 0 {
			form.Set("payment_intent_data[application_fee_amount]", strconv.FormatInt(in.Fee, 10))
		}
	}
	resp, err := s.mustAs(in.Account, "init", "POST", "/v1/checkout/sessions", form, "open:"+in.Reference)
	if err != nil {
		return nil, err
	}
	id, secret := textOf(resp["id"]), textOf(resp["client_secret"])
	if id == "" || secret == "" {
		return nil, s.odd("init", "no session in the answer")
	}
	return &capitalpayment.OpenedPurchase{ID: id, Secret: secret}, nil
}

func (s *Stripe) ReadPurchase(id, account string) (*capitalpayment.Purchased, error) {
	d, refused, err := s.doAs(account, "verify", "GET", "/v1/checkout/sessions/"+url.PathEscape(id)+"?expand%5B%5D=payment_intent.latest_charge.balance_transaction", nil)
	if err != nil {
		return nil, err
	}
	if refused != nil {
		if refused.StatusCode == http.StatusNotFound || refused.Code == "resource_missing" {
			return &capitalpayment.Purchased{ID: id, State: capitalpayment.PurchaseUnknown, Message: refused.Message}, nil
		}
		return nil, s.refusedError("verify", refused)
	}
	if textOf(d["id"]) != id {
		return nil, s.odd("verify", "the answer is not for this session")
	}
	out := &capitalpayment.Purchased{ID: id, Reference: textOf(d["client_reference_id"]), Amount: whole(d["amount_total"]),
		Currency: strings.ToUpper(textOf(d["currency"])), Account: account, Meta: map[string]string{}}
	if meta, _ := d["metadata"].(map[string]any); meta != nil {
		for k, v := range meta {
			out.Meta[k] = textOf(v)
		}
	}
	out.Product = out.Meta[capitalpayment.MetaProduct]
	pi, _ := d["payment_intent"].(map[string]any)
	out.Transaction = stripeID(d["payment_intent"])
	charge, _ := pi["latest_charge"].(map[string]any)
	if last, _ := pi["last_payment_error"].(map[string]any); last != nil {
		out.Message = stripeErrorOf(last).Message
	}
	switch status, paid := textOf(d["status"]), textOf(d["payment_status"]); {
	case status == "complete" && paid == "paid":
		if out.Amount <= 0 || out.Currency == "" || out.Transaction == "" {
			return nil, s.odd("verify", "a paid session without an amount, currency or payment")
		}
		out.State, out.Message = capitalpayment.PurchasePaid, ""
		if back := whole(charge["amount_refunded"]); back > 0 && back >= whole(charge["amount"]) {
			out.State = capitalpayment.PurchaseReversed
		}
		out.Disputed, _ = charge["disputed"].(bool)
	case status == "complete" && textOf(pi["status"]) == "processing":
		out.State = capitalpayment.PurchasePending
	case status == "complete", status == "expired": // complete and not paid: a delayed payment that failed
		out.State = capitalpayment.PurchaseFailed
	default:
		out.State = capitalpayment.PurchaseOpen
	}
	if t := whole(charge["created"]); t > 0 {
		out.PaidAt = time.Unix(t, 0).UTC()
	}
	if how, _ := charge["payment_method_details"].(map[string]any); how != nil {
		out.Channel = textOf(how["type"])
	}
	// The balance's fee holds the host's own on a connected account. It is in the currency the
	// account keeps its balance in, which need not be the payment's.
	if bt, _ := charge["balance_transaction"].(map[string]any); bt != nil && strings.EqualFold(textOf(bt["currency"]), out.Currency) {
		fee := whole(bt["fee"])
		if list, _ := bt["fee_details"].([]any); len(list) > 0 {
			fee = 0
			for _, v := range list {
				if f, _ := v.(map[string]any); textOf(f["type"]) != "application_fee" {
					fee += whole(f["amount"])
				}
			}
		} else {
			fee -= whole(pi["application_fee_amount"])
		}
		out.ProviderFee, out.FeeKnown = max(fee, 0), true
	}
	return out, nil
}

func (s *Stripe) RefundPurchase(in capitalpayment.RefundInput) (*capitalpayment.Refunded, error) {
	if was, err := s.ReadRefund(in); err != nil || was.State != capitalpayment.RefundUnknown {
		return was, err
	}
	form := url.Values{}
	form.Set("payment_intent", in.Transaction)
	form.Set("amount", strconv.FormatInt(in.Amount, 10))
	form.Set("metadata[reference]", in.Reference)
	if in.Reason != "" {
		form.Set("metadata[reason]", clip(in.Reason, 500))
	}
	if in.Account != "" && in.ReturnFee {
		form.Set("refund_application_fee", "true")
	}
	resp, err := s.mustAs(in.Account, "refund", "POST", "/v1/refunds", form, "refund:"+in.Reference)
	if err != nil {
		return nil, err
	}
	return stripeRefund(in, resp), nil
}

// ReadRefund finds the refund with the reference in its metadata, among those of the payment.
func (s *Stripe) ReadRefund(in capitalpayment.RefundInput) (*capitalpayment.Refunded, error) {
	after := ""
	for page := 0; page < 10; page++ {
		path := "/v1/refunds?limit=100&payment_intent=" + url.QueryEscape(in.Transaction)
		if after != "" {
			path += "&starting_after=" + url.QueryEscape(after)
		}
		resp, err := s.mustAs(in.Account, "refund", "GET", path, nil)
		if err != nil {
			return nil, err
		}
		list, _ := resp["data"].([]any)
		for _, v := range list {
			r, _ := v.(map[string]any)
			meta, _ := r["metadata"].(map[string]any)
			if textOf(meta["reference"]) == in.Reference {
				return stripeRefund(in, r), nil
			}
			after = textOf(r["id"])
		}
		if more, _ := resp["has_more"].(bool); !more || after == "" {
			break
		}
	}
	return &capitalpayment.Refunded{Reference: in.Reference, State: capitalpayment.RefundUnknown}, nil
}

func stripeRefund(in capitalpayment.RefundInput, r map[string]any) *capitalpayment.Refunded {
	out := &capitalpayment.Refunded{ID: textOf(r["id"]), Reference: in.Reference, State: capitalpayment.RefundPending, Amount: whole(r["amount"])}
	switch textOf(r["status"]) {
	case "succeeded":
		out.State = capitalpayment.RefundDone
	case "failed", "canceled":
		out.State = capitalpayment.RefundFailed
		out.Message = orStr(textOf(r["failure_reason"]), "the refund failed at Stripe")
	case "requires_action":
		out.Message = "Stripe waits for the customer to say where the money goes"
	}
	return out
}

// CreateAccount makes an Express account: the merchant gives Stripe the rest on Stripe's own pages
// (AccountLink).
func (s *Stripe) CreateAccount(in capitalpayment.AccountInput) (*capitalpayment.Account, error) {
	form := url.Values{}
	form.Set("type", "express")
	if in.Country != "" {
		form.Set("country", strings.ToUpper(in.Country))
	}
	if in.Email != "" {
		form.Set("email", in.Email)
	}
	if in.Name != "" {
		form.Set("business_profile[name]", in.Name)
	}
	form.Set("capabilities[card_payments][requested]", "true")
	form.Set("capabilities[transfers][requested]", "true")
	tag := orStr(capitalpayment.ProductTag(in.Product), in.Product)
	form.Set("metadata["+capitalpayment.MetaProduct+"]", tag)
	form.Set("metadata[workspaceId]", in.Workspace)
	resp, err := s.mustAs("", "account", "POST", "/v1/accounts", form, chargeKey("account:"+tag+":"+in.Workspace, form.Encode()))
	if err != nil {
		return nil, err
	}
	return s.account(resp)
}

// UpdateAccount: the merchant changes a connected account on Stripe's own pages.
func (s *Stripe) UpdateAccount(string, capitalpayment.AccountInput) (*capitalpayment.Account, error) {
	return nil, capitalpayment.ErrNotSupported
}

func (s *Stripe) ReadAccount(id string) (*capitalpayment.Account, error) {
	resp, err := s.mustAs("", "account", "GET", "/v1/accounts/"+url.PathEscape(id), nil)
	if err != nil {
		return nil, err
	}
	return s.account(resp)
}

func (s *Stripe) account(d map[string]any) (*capitalpayment.Account, error) {
	id := textOf(d["id"])
	if id == "" {
		return nil, s.odd("account", "no account in the answer")
	}
	yes := func(k string) bool { b, _ := d[k].(bool); return b }
	profile, _ := d["business_profile"].(map[string]any)
	meta, _ := d["metadata"].(map[string]any)
	out := &capitalpayment.Account{ID: id, Ready: yes("charges_enabled") && yes("payouts_enabled"), Submitted: yes("details_submitted"),
		Name: textOf(profile["name"]), Product: textOf(meta[capitalpayment.MetaProduct]), Country: textOf(d["country"]),
		Currency: strings.ToUpper(textOf(d["default_currency"]))}
	if req, _ := d["requirements"].(map[string]any); req != nil {
		list, _ := req["currently_due"].([]any)
		for _, v := range list {
			out.Missing = append(out.Missing, textOf(v))
		}
		out.Message = textOf(req["disabled_reason"])
	}
	out.Verified = out.Ready && len(out.Missing) == 0
	if banks, _ := d["external_accounts"].(map[string]any); banks != nil {
		if list, _ := banks["data"].([]any); len(list) > 0 {
			b, _ := list[0].(map[string]any)
			out.Bank, out.Last4 = orStr(textOf(b["bank_name"]), textOf(b["brand"])), textOf(b["last4"])
		}
	}
	return out, nil
}

func (s *Stripe) AccountLink(id, returnURL, refreshURL string) (string, error) {
	form := url.Values{}
	form.Set("account", id)
	form.Set("type", "account_onboarding")
	form.Set("return_url", returnURL)
	form.Set("refresh_url", orStr(refreshURL, returnURL))
	resp, err := s.mustAs("", "account", "POST", "/v1/account_links", form)
	if err != nil {
		return "", err
	}
	link := textOf(resp["url"])
	if link == "" {
		return "", s.odd("account", "no page in the answer")
	}
	return link, nil
}

// Banks and ResolveBank: Stripe asks the merchant itself.
func (s *Stripe) Banks(string) ([]capitalpayment.Bank, error) {
	return nil, capitalpayment.ErrNotSupported
}

func (s *Stripe) ResolveBank(string, string) (string, error) {
	return "", capitalpayment.ErrNotSupported
}

func (s *Stripe) mustAs(account, op, method, path string, form url.Values, key ...string) (map[string]any, error) {
	out, refused, err := s.doAs(account, op, method, path, form, key...)
	if err != nil {
		return nil, err
	}
	if refused != nil {
		return nil, s.refusedError(op, refused)
	}
	return out, nil
}

func (s *Stripe) refusedError(op string, r *refusal) error {
	return &capitalpayment.ProviderError{Provider: "stripe", Op: op, StatusCode: r.StatusCode, Code: r.Code, Message: r.Message}
}

func (s *Stripe) odd(op, msg string) error {
	return &capitalpayment.ProviderError{Provider: "stripe", Op: op, StatusCode: http.StatusOK, Message: msg}
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}
