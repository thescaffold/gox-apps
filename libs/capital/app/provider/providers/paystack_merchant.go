package providers

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	capitalpayment "github.com/thescaffold/gox-apps/libs/capital/app/payment"
)

// Paystack as a payment.Merchant: a payment opened by the server and finished in the popup
// (resumeTransaction), to a merchant's subaccount when it has one. The split is flat
// (transaction_charge is what the host keeps), and the subaccount bears Paystack's own fee.

var _ capitalpayment.MerchantAccounts = (*Paystack)(nil)

// metaMine is under what the host's own custom data goes, apart from the tag's.
const metaMine = "data"

func (p *Paystack) OpenPurchase(in capitalpayment.Purchase) (*capitalpayment.OpenedPurchase, error) {
	meta := paystackTag(in.Product, in.Workspace, in.User)
	if len(in.Meta) > 0 {
		meta[metaMine] = in.Meta
	}
	body := map[string]any{"email": in.Email, "amount": in.Amount, "currency": strings.ToUpper(in.Currency), "reference": in.Reference, "metadata": meta}
	if len(in.Channels) > 0 {
		body["channels"] = in.Channels
	}
	if in.ReturnURL != "" {
		body["callback_url"] = in.ReturnURL
	}
	if in.Account != "" {
		if in.Fee < 0 || in.Fee >= in.Amount {
			return nil, &capitalpayment.ProviderError{Provider: "paystack", Op: "init", StatusCode: http.StatusBadRequest, Code: capitalpayment.CodeInvalidRequest,
				Message: fmt.Sprintf("a fee of %d on %d", in.Fee, in.Amount)}
		}
		body["subaccount"], body["bearer"] = in.Account, "subaccount"
		if in.Fee > 0 {
			body["transaction_charge"] = in.Fee // without it the subaccount's own share counts: all of it
		}
	}
	resp, err := p.must("init", "POST", "/transaction/initialize", body)
	if pe, ok := capitalpayment.IsProviderError(err); ok && duplicateReference(pe.Message) {
		pe.Code = capitalpayment.CodeReferenceUsed
	}
	if err != nil {
		return nil, err
	}
	data, _ := resp["data"].(map[string]any)
	code, _ := data["access_code"].(string)
	if got, _ := data["reference"].(string); code == "" || got != in.Reference {
		return nil, p.odd("init", "no access code for this reference in the answer")
	}
	return &capitalpayment.OpenedPurchase{ID: in.Reference, AccessCode: code}, nil
}

// ReadPurchase reads the transaction of reference; the account is not needed, and is in the answer.
func (p *Paystack) ReadPurchase(reference, _ string) (*capitalpayment.Purchased, error) {
	resp, refused, err := p.do("verify", "GET", "/transaction/verify/"+url.PathEscape(reference), nil)
	if err != nil {
		return nil, err
	}
	if refused != nil {
		if notFound(refused) {
			return &capitalpayment.Purchased{ID: reference, Reference: reference, State: capitalpayment.PurchaseUnknown, Message: refused.Message}, nil
		}
		return nil, p.refusedError("verify", refused)
	}
	data, _ := resp["data"].(map[string]any)
	if got, _ := data["reference"].(string); data == nil || got != reference {
		return nil, p.odd("verify", "the answer is not for this reference")
	}
	str := func(m map[string]any, k string) string { s, _ := m[k].(string); return s }
	meta := paystackMeta(data)
	out := &capitalpayment.Purchased{ID: reference, Reference: reference, Amount: whole(data["amount"]), Currency: strings.ToUpper(str(data, "currency")),
		Channel: str(data, "channel"), Message: str(data, "gateway_response"), Product: str(meta, capitalpayment.MetaProduct),
		Meta: map[string]string{}, Transaction: numericString(data["id"])}
	if mine, _ := meta[metaMine].(map[string]any); mine != nil {
		for k, v := range mine {
			out.Meta[k] = numericString(v)
		}
	}
	if sub, _ := data["subaccount"].(map[string]any); sub != nil {
		out.Account = str(sub, "subaccount_code")
	}
	if _, ok := data["fees"].(float64); ok {
		out.ProviderFee, out.FeeKnown = whole(data["fees"]), true
	}
	for _, k := range []string{"paid_at", "paidAt"} {
		if t, err := time.Parse(time.RFC3339, str(data, k)); err == nil {
			out.PaidAt = t
			break
		}
	}
	switch status := str(data, "status"); status {
	case "success":
		if out.Amount <= 0 || out.Currency == "" || out.Transaction == "" {
			return nil, p.odd("verify", "a paid transaction without an amount, currency or id")
		}
		out.State = capitalpayment.PurchasePaid
	case "reversed":
		out.State = capitalpayment.PurchaseReversed
	case "pending", "processing", "queued":
		out.State = capitalpayment.PurchasePending
	case "failed":
		out.State = capitalpayment.PurchaseFailed
	default: // "abandoned" is a popup nobody paid in yet, "ongoing" one somebody is in: both can still be paid
		out.State = capitalpayment.PurchaseOpen
	}
	return out, nil
}

func (p *Paystack) RefundPurchase(in capitalpayment.RefundInput) (*capitalpayment.Refunded, error) {
	if was, err := p.ReadRefund(in); err != nil || was.State != capitalpayment.RefundUnknown {
		return was, err
	}
	note := in.Reference
	if in.Reason != "" {
		note += " " + in.Reason
	}
	resp, err := p.must("refund", "POST", "/refund", map[string]any{"transaction": in.Transaction, "amount": in.Amount,
		"currency": strings.ToUpper(in.Currency), "merchant_note": note})
	if err != nil {
		return nil, err
	}
	data, _ := resp["data"].(map[string]any)
	return paystackRefund(in, data), nil
}

// ReadRefund finds the refund whose merchant note starts with the reference, among those of the
// transaction: Paystack keeps no reference of the host's on a refund.
func (p *Paystack) ReadRefund(in capitalpayment.RefundInput) (*capitalpayment.Refunded, error) {
	for page := 1; page <= 10; page++ {
		resp, refused, err := p.do("refund", "GET", fmt.Sprintf("/refund?transaction=%s&perPage=100&page=%d", url.QueryEscape(in.Transaction), page), nil)
		if err != nil {
			return nil, err
		}
		if refused != nil {
			if notFound(refused) {
				break
			}
			return nil, p.refusedError("refund", refused)
		}
		list, _ := resp["data"].([]any)
		for _, v := range list {
			r, _ := v.(map[string]any)
			note, _ := r["merchant_note"].(string)
			if first, _, _ := strings.Cut(note, " "); first == in.Reference {
				return paystackRefund(in, r), nil
			}
		}
		if len(list) < 100 {
			break
		}
	}
	return &capitalpayment.Refunded{Reference: in.Reference, State: capitalpayment.RefundUnknown}, nil
}

func paystackRefund(in capitalpayment.RefundInput, r map[string]any) *capitalpayment.Refunded {
	out := &capitalpayment.Refunded{ID: numericString(r["id"]), Reference: in.Reference, State: capitalpayment.RefundPending, Amount: in.Amount}
	if n := whole(r["amount"]); n > 0 {
		out.Amount = n
	}
	status, _ := r["status"].(string)
	switch status {
	case "processed":
		out.State = capitalpayment.RefundDone
	case "failed":
		out.State = capitalpayment.RefundFailed
		out.Message = "the refund failed at Paystack"
	case "needs-attention":
		out.Message = "Paystack needs the customer's bank account to refund this (see its dashboard)"
	}
	return out
}

// CreateAccount makes a subaccount that gets all of a payment but the fee each payment names.
func (p *Paystack) CreateAccount(in capitalpayment.AccountInput) (*capitalpayment.Account, error) {
	tag := orStr(capitalpayment.ProductTag(in.Product), in.Product)
	// this call takes its custom data as a string of JSON
	meta, _ := json.Marshal(map[string]any{capitalpayment.MetaProduct: tag, "workspaceId": in.Workspace})
	resp, err := p.must("account", "POST", "/subaccount", map[string]any{"business_name": in.Name, "settlement_bank": in.Bank, "account_number": in.Number,
		"percentage_charge": 0, "primary_contact_email": in.Email, "description": tag, "metadata": string(meta)})
	if err != nil {
		return nil, err
	}
	return p.account(resp)
}

// UpdateAccount changes the bank account, and the name, a subaccount is settled to.
func (p *Paystack) UpdateAccount(id string, in capitalpayment.AccountInput) (*capitalpayment.Account, error) {
	resp, err := p.must("account", "PUT", "/subaccount/"+url.PathEscape(id), map[string]any{"business_name": in.Name, "settlement_bank": in.Bank,
		"account_number": in.Number, "primary_contact_email": in.Email})
	if err != nil {
		return nil, err
	}
	return p.account(resp)
}

func (p *Paystack) ReadAccount(id string) (*capitalpayment.Account, error) {
	resp, err := p.must("account", "GET", "/subaccount/"+url.PathEscape(id), nil)
	if err != nil {
		return nil, err
	}
	return p.account(resp)
}

// account reads a subaccount. Ready is Paystack's active; is_verified is given as it is and not
// asked for, because Paystack settles to subaccounts it has not marked.
func (p *Paystack) account(resp map[string]any) (*capitalpayment.Account, error) {
	d, _ := resp["data"].(map[string]any)
	str := func(k string) string { s, _ := d[k].(string); return s }
	if str("subaccount_code") == "" {
		return nil, p.odd("account", "no subaccount in the answer")
	}
	active, known := d["active"].(bool)
	if n, ok := d["active"].(float64); ok {
		active, known = n != 0, true
	}
	verified, _ := d["is_verified"].(bool)
	out := &capitalpayment.Account{ID: str("subaccount_code"), Ready: active || !known, Submitted: true, Verified: verified, Name: str("business_name"),
		Bank: str("settlement_bank"), Currency: strings.ToUpper(str("currency")), Country: "", Product: orStr(textOf(paystackMeta(d)[capitalpayment.MetaProduct]), str("description"))}
	if n := str("account_number"); len(n) >= 4 {
		out.Last4 = n[len(n)-4:]
	}
	if !out.Ready {
		out.Message = "Paystack has switched this account off"
	}
	return out, nil
}

// AccountLink: a subaccount has no pages of its own.
func (p *Paystack) AccountLink(string, string, string) (string, error) {
	return "", capitalpayment.ErrNotSupported
}

func (p *Paystack) Banks(currency string) ([]capitalpayment.Bank, error) {
	var out []capitalpayment.Bank
	next := ""
	for page := 0; page < 20; page++ {
		resp, err := p.must("banks", "GET", "/bank?use_cursor=true&perPage=100&currency="+url.QueryEscape(strings.ToUpper(currency))+"&next="+url.QueryEscape(next), nil)
		if err != nil {
			return nil, err
		}
		list, _ := resp["data"].([]any)
		for _, v := range list {
			b, _ := v.(map[string]any)
			if active, ok := b["active"].(bool); ok && !active {
				continue
			}
			code, name := textOf(b["code"]), textOf(b["name"])
			if code != "" && name != "" {
				out = append(out, capitalpayment.Bank{Code: code, Name: name})
			}
		}
		meta, _ := resp["meta"].(map[string]any)
		if next = textOf(meta["next"]); next == "" {
			break
		}
	}
	return out, nil
}

func (p *Paystack) ResolveBank(bank, number string) (string, error) {
	resp, err := p.must("banks", "GET", "/bank/resolve?account_number="+url.QueryEscape(number)+"&bank_code="+url.QueryEscape(bank), nil)
	if err != nil {
		return "", err
	}
	data, _ := resp["data"].(map[string]any)
	name := textOf(data["account_name"])
	if name == "" {
		return "", p.odd("banks", "no name for this account in the answer")
	}
	return name, nil
}

// must is do for calls where a refusal is the host's error too.
func (p *Paystack) must(op, method, path string, body map[string]any) (map[string]any, error) {
	resp, refused, err := p.do(op, method, path, body)
	if err != nil {
		return nil, err
	}
	if refused != nil {
		return nil, p.refusedError(op, refused)
	}
	return resp, nil
}

func (p *Paystack) refusedError(op string, r *refusal) error {
	return &capitalpayment.ProviderError{Provider: "paystack", Op: op, StatusCode: r.StatusCode, Code: r.Code, Message: r.Message}
}

// odd is an answer that came and can't be used: nothing is settled by it.
func (p *Paystack) odd(op, msg string) error {
	return &capitalpayment.ProviderError{Provider: "paystack", Op: op, StatusCode: http.StatusOK, Message: msg}
}

func notFound(r *refusal) bool {
	return r.StatusCode == http.StatusNotFound || r.Code == "transaction_not_found" || strings.Contains(strings.ToLower(r.Message), "not found")
}

func textOf(v any) string { s, _ := v.(string); return s }

// whole is a number of minor units as JSON brings it.
func whole(v any) int64 {
	switch n := v.(type) {
	case float64:
		return int64(math.Round(n))
	case string:
		var f json.Number = json.Number(n)
		i, _ := f.Int64()
		return i
	}
	return 0
}
