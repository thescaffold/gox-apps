// Package providers ports ntx-apps/libs/capital/src/api/provider/providers/.
// Each file here implements payment.Provider against a real third-party
// payment rail. Constructors read credentials from env and tolerate empty
// values — missing keys cause HTTP calls to fail predictably rather than
// panic at boot.
package providers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"strings"

	capitalpayment "github.com/thescaffold/gox-apps/libs/capital/app/payment"
	capitalprovider "github.com/thescaffold/gox-apps/libs/capital/app/provider"
)

// Paystack mirrors ntx-apps/libs/capital/src/api/provider/providers/paystack/paystack.service.ts.
type Paystack struct {
	baseURL   string
	secretKey string
	client    *http.Client
}

// NewPaystack reads PSK_BASE_URL / PSK_SECRET_KEY from env. Defaults match
// the TS service.
func NewPaystack() *Paystack {
	base := os.Getenv("PSK_BASE_URL")
	if base == "" {
		base = "https://api.paystack.co"
	}
	return &Paystack{
		baseURL:   base,
		secretKey: os.Getenv("PSK_SECRET_KEY"),
		client:    &http.Client{},
	}
}

func (p *Paystack) Name() string { return "paystack" }

// Init mirrors TS — returns a Paystack-prefixed reference for the
// client-side checkout (no server-side initialise call required).
func (p *Paystack) Init(firstName, lastName, email, userID, clientID, workspaceID string, amount float64, currency string) (map[string]any, error) {
	return map[string]any{"reference": capitalpayment.NewReference(clientID, capitalpayment.KindPay, "PSK")}, nil
}

// InitCheck opens a card check. Paystack saves a card only with a charge, so
// the browser charges amount (Paystack's smallest charge in currency) and
// VerifyCheck refunds it.
func (p *Paystack) InitCheck(firstName, lastName, email, userID, clientID, workspaceID string, amount float64, currency string) (map[string]any, error) {
	return map[string]any{"reference": capitalpayment.NewReference(clientID, capitalpayment.KindCheck, "PSK"), "check": capitalpayment.CheckRefund}, nil
}

// VerifyCheck verifies the card check of reference as Verify does, then
// refunds what it took. When the refund fails the card is still saved
// (Status true) with Code CodeRefundFailed: call Refund again.
func (p *Paystack) VerifyCheck(userID, clientID, workspaceID, reference string, amount float64, currency string) (*capitalpayment.ProviderResponse, error) {
	resp, err := p.Verify(userID, clientID, workspaceID, reference, amount, currency)
	if err != nil || resp == nil || !resp.Status {
		return resp, err
	}
	refund, err := p.Refund(reference, 0, currency)
	switch {
	case err != nil:
		resp.Code, resp.Message = capitalpayment.CodeRefundFailed, "Card verified; refunding the check failed: "+err.Error()
	case refund == nil || !refund.Status:
		msg := "no answer"
		if refund != nil {
			msg = refund.Message
		}
		resp.Code, resp.Message = capitalpayment.CodeRefundFailed, "Card verified; refunding the check failed: "+msg
	default:
		resp.Message = "Card verified; the check is refunded"
	}
	return resp, nil
}

// Refund — POST /refund {transaction} — gives back the transaction of
// reference: amount of it, or all of it when amount is 0. Paystack queues
// refunds; Status true means it accepted one, or had already reversed the
// transaction in full.
func (p *Paystack) Refund(reference string, amount float64, currency string) (*capitalpayment.ProviderResponse, error) {
	body := map[string]any{"transaction": reference}
	if amount > 0 {
		body["amount"] = int64(math.Round(amount))
		if currency != "" {
			body["currency"] = currency
		}
	}
	resp, refused, err := p.do("refund", "POST", "/refund", body)
	if err != nil {
		return nil, err
	}
	if refused != nil {
		if strings.Contains(strings.ToLower(refused.Message), "fully reversed") {
			return &capitalpayment.ProviderResponse{Status: true, Title: "Refund", Message: refused.Message,
				Data: map[string]any{"reference": reference, "status": "processed"}}, nil
		}
		return refused.response("Refund failed: "), nil
	}
	msg, _ := resp["message"].(string)
	data, _ := resp["data"].(map[string]any)
	status, _ := data["status"].(string)
	return &capitalpayment.ProviderResponse{Status: true, Title: "Refund", Message: orStr(msg, "Refund queued"),
		Data: map[string]any{"reference": reference, "status": status}}, nil
}

// Verify mirrors TS — calls GET /transaction/verify/:reference, validates the
// authorization is reusable, and returns the card-link payload on success.
func (p *Paystack) Verify(userID, clientID, workspaceID, reference string, amount float64, currency string) (*capitalpayment.ProviderResponse, error) {
	resp, refused, err := p.do("verify", "GET", "/transaction/verify/"+url.PathEscape(reference), nil)
	if err != nil {
		return nil, err
	}
	if refused != nil {
		return refused.response("Charge verification failed: "), nil
	}
	data, _ := resp["data"].(map[string]any)
	if data == nil {
		return &capitalpayment.ProviderResponse{Status: false, Title: "Payment", Message: "Unable to verify your payment"}, nil
	}
	gotRef, _ := data["reference"].(string)
	status, _ := data["status"].(string)
	gotAmount, _ := data["amount"].(float64)
	gotCurrency, _ := data["currency"].(string)
	if gotRef == "" || status == "" || gotAmount == 0 || gotCurrency == "" {
		return &capitalpayment.ProviderResponse{Status: false, Title: "Payment", Message: "Unable to verify your payment"}, nil
	}
	if gotRef != reference {
		return &capitalpayment.ProviderResponse{Status: false, Title: "Payment", Message: "Request and response has different transaction reference"}, nil
	}
	if status != "success" {
		msg, _ := data["gateway_response"].(string)
		return &capitalpayment.ProviderResponse{Status: false, Title: "Payment", Message: orStr(msg, "Payment verification was not successful"), Code: status}, nil
	}
	if other := foreignTo(clientID, data); other != "" {
		return &capitalpayment.ProviderResponse{Status: false, Title: "Payment", Message: "The payment is for another product (" + other + ")"}, nil
	}
	if gotAmount < amount {
		return &capitalpayment.ProviderResponse{Status: false, Title: "Payment", Message: "The amount paid is less than the expected amount"}, nil
	}
	authz, _ := data["authorization"].(map[string]any)
	reusable, _ := authz["reusable"].(bool)
	if authz == nil || !reusable {
		return &capitalpayment.ProviderResponse{Status: false, Title: "Payment", Message: "The provided provider is not reusable for later charge"}, nil
	}
	customer, _ := data["customer"].(map[string]any)
	signature, _ := authz["signature"].(string)
	authCode, _ := authz["authorization_code"].(string)
	cardCountry, _ := authz["country_code"].(string)
	custEmail, _ := customer["email"].(string)

	return &capitalpayment.ProviderResponse{
		Status: true, Title: "Payment", Message: "Payment successfully verified",
		Data: capitalpayment.CardLinkData{
			Type:      "card",
			Signature: signature,
			Email:     custEmail,
			Token:     authCode,
			Country:   cardCountry,
			Meta: map[string]any{
				"first6":  authz["bin"],
				"last4":   authz["last4"],
				"country": cardCountry,
				"type":    authz["provider_type"],
				"expiry":  joinExpiry(authz["exp_month"], authz["exp_year"]),
				"issuer":  authz["bank"],
			},
		},
	}, nil
}

// Paid reads the transaction of reference, paid by any channel. A reference Paystack doesn't know
// (the popup was never paid in) is nothing taken.
func (p *Paystack) Paid(reference string) (*capitalpayment.Taken, error) {
	resp, refused, err := p.do("verify", "GET", "/transaction/verify/"+url.PathEscape(reference), nil)
	if err != nil {
		return nil, err
	}
	if refused != nil {
		return &capitalpayment.Taken{Message: refused.Message}, nil
	}
	data, _ := resp["data"].(map[string]any)
	got, _ := data["reference"].(string)
	if data == nil || got != reference {
		return nil, &capitalpayment.ProviderError{Provider: "paystack", Op: "verify", StatusCode: http.StatusOK, Message: "the answer is not for this reference"}
	}
	status, _ := data["status"].(string)
	amount, _ := data["amount"].(float64)
	out := &capitalpayment.Taken{Amount: int64(math.Round(amount))}
	out.Currency, _ = data["currency"].(string)
	out.Channel, _ = data["channel"].(string)
	out.Message, _ = data["gateway_response"].(string)
	out.Product, _ = paystackMeta(data)[capitalpayment.MetaProduct].(string)
	switch status {
	case "success":
		if out.Amount <= 0 || out.Currency == "" {
			return nil, &capitalpayment.ProviderError{Provider: "paystack", Op: "verify", StatusCode: http.StatusOK, Message: "a paid transaction without an amount"}
		}
		out.Paid = true
	case "pending", "processing", "ongoing", "queued":
		out.Pending = true
	}
	return out, nil
}

// Charge mirrors TS — POST /transaction/charge_authorization with the saved
// authorization_code, returns paid status. Paystack refuses a reference it has
// seen, so a retry after a lost answer charges once; Charge then reads what
// became of the first attempt and answers with that. A failed charge comes back as
// Status false with Paystack's gateway_response; no answer as an error.
func (p *Paystack) Charge(provider *capitalprovider.Provider, userID, clientID, workspaceID, reference string, amount float64, currency string) (*capitalpayment.ProviderResponse, error) {
	if provider == nil {
		return &capitalpayment.ProviderResponse{Status: false, Title: "Payment", Message: "No card to charge", Code: capitalpayment.CodeInvalidRequest}, nil
	}
	body := map[string]any{
		"authorization_code": deref(provider.Token),
		"email":              deref(provider.Email),
		"amount":             int64(math.Round(amount)),
		"currency":           provider.Currency,
		"reference":          reference,
	}
	// this call takes its custom data as a string of JSON (Open's takes an object)
	meta, _ := json.Marshal(paystackTag(clientID, workspaceID, userID))
	body["metadata"] = string(meta)
	resp, refused, err := p.do("charge", "POST", "/transaction/charge_authorization", body)
	if err != nil {
		return nil, err
	}
	if refused != nil {
		if duplicateReference(refused.Message) {
			// A retry of a charge Paystack already took (its answer was lost):
			// Paystack refuses the reference again, so read what became of it.
			return p.outcomeOf(reference, amount)
		}
		return refused.response(""), nil
	}
	data, _ := resp["data"].(map[string]any)
	if data == nil {
		msg, _ := resp["message"].(string)
		return &capitalpayment.ProviderResponse{Status: false, Title: "Payment", Message: orStr(msg, "Unable to charge provider"), Code: capitalpayment.CodeDeclined}, nil
	}
	return paystackOutcome(data, reference, amount), nil
}

// Open opens a payment the browser goes on with by its access code (Paystack's popup:
// resumeTransaction). The amount and the product's tag are then the server's, not the browser's.
func (p *Paystack) Open(in capitalpayment.OpenInput) (string, error) {
	body := map[string]any{"email": in.Email, "amount": in.Amount, "currency": strings.ToUpper(in.Currency), "reference": in.Reference,
		"metadata": paystackTag(in.Product, in.WorkspaceID, in.UserID)}
	if len(in.Channels) > 0 {
		body["channels"] = in.Channels
	}
	resp, refused, err := p.do("init", "POST", "/transaction/initialize", body)
	if err != nil {
		return "", err
	}
	if refused != nil {
		return "", &capitalpayment.ProviderError{Provider: "paystack", Op: "init", StatusCode: refused.StatusCode, Code: refused.Code, Message: refused.Message}
	}
	data, _ := resp["data"].(map[string]any)
	code, _ := data["access_code"].(string)
	if got, _ := data["reference"].(string); code == "" || got != in.Reference {
		return "", &capitalpayment.ProviderError{Provider: "paystack", Op: "init", StatusCode: http.StatusOK, Message: "no access code for this reference in the answer"}
	}
	return code, nil
}

// Settled reads what became of the charge of reference; (nil, nil) when Paystack never got it.
func (p *Paystack) Settled(_ *capitalprovider.Provider, reference string, amount float64, currency string) (*capitalpayment.ProviderResponse, error) {
	resp, refused, err := p.do("charge", "GET", "/transaction/verify/"+url.PathEscape(reference), nil)
	if err != nil {
		return nil, err
	}
	if refused != nil {
		if refused.StatusCode == http.StatusNotFound || refused.Code == "transaction_not_found" || strings.Contains(strings.ToLower(refused.Message), "not found") {
			return nil, nil
		}
		return nil, &capitalpayment.ProviderError{Provider: "paystack", Op: "charge", StatusCode: refused.StatusCode, Code: refused.Code, Message: refused.Message}
	}
	return paystackSettled(resp, reference, amount)
}

// paystackTag is a payment's custom data: whose it is, and the product again under custom_fields,
// which Paystack's dashboard shows.
func paystackTag(client, workspaceID, userID string) map[string]any {
	product := orStr(capitalpayment.ProductTag(client), client)
	return map[string]any{
		capitalpayment.MetaProduct: product, "workspaceId": workspaceID, "userId": userID,
		"custom_fields": []map[string]any{{"display_name": "Product", "variable_name": capitalpayment.MetaProduct, "value": product}},
	}
}

// paystackMeta is a transaction's custom data: Paystack gives it back as an object or as the
// string of JSON it was sent.
func paystackMeta(data map[string]any) map[string]any {
	switch m := data["metadata"].(type) {
	case map[string]any:
		return m
	case string:
		var out map[string]any
		_ = json.Unmarshal([]byte(m), &out)
		return out
	}
	return nil
}

// foreignTo is the product a transaction is tagged with when that is not client, else "".
func foreignTo(client string, data map[string]any) string {
	got, _ := paystackMeta(data)[capitalpayment.MetaProduct].(string)
	if got == "" || strings.EqualFold(got, client) {
		return ""
	}
	return got
}

// duplicateReference: Paystack's refusal of a reference it has seen
// ("Duplicate Transaction Reference").
func duplicateReference(msg string) bool {
	m := strings.ToLower(msg)
	return strings.Contains(m, "duplicate") && strings.Contains(m, "reference")
}

// outcomeOf is what became of the transaction of reference.
func (p *Paystack) outcomeOf(reference string, amount float64) (*capitalpayment.ProviderResponse, error) {
	resp, refused, err := p.do("charge", "GET", "/transaction/verify/"+url.PathEscape(reference), nil)
	if err != nil {
		return nil, err
	}
	if refused != nil {
		return nil, &capitalpayment.ProviderError{Provider: "paystack", Op: "charge", StatusCode: refused.StatusCode, Code: refused.Code,
			Message: "the reference was used before, and its transaction could not be read: " + refused.Message}
	}
	return paystackSettled(resp, reference, amount)
}

// paystackSettled is the outcome of the transaction a verify answered with.
func paystackSettled(resp map[string]any, reference string, amount float64) (*capitalpayment.ProviderResponse, error) {
	data, _ := resp["data"].(map[string]any)
	if data == nil {
		return nil, &capitalpayment.ProviderError{Provider: "paystack", Op: "charge", StatusCode: http.StatusOK, Message: "the reference was used before, and its transaction could not be read"}
	}
	if got, _ := data["amount"].(float64); int64(got) != int64(math.Round(amount)) {
		return nil, &capitalpayment.ProviderError{Provider: "paystack", Op: "charge", StatusCode: http.StatusOK,
			Message: fmt.Sprintf("the reference was used before for another amount (%d, not %d)", int64(got), int64(math.Round(amount)))}
	}
	return paystackOutcome(data, reference, amount), nil
}

// paystackOutcome reads a transaction's status (a charge's answer, or a
// verified transaction).
func paystackOutcome(data map[string]any, reference string, amount float64) *capitalpayment.ProviderResponse {
	status, _ := data["status"].(string)
	reason, _ := data["gateway_response"].(string)
	switch status {
	case "success":
		return &capitalpayment.ProviderResponse{
			Status: true, Title: "Payment", Message: "Provider charge successful",
			Data: map[string]any{"reference": reference, "amount": amount},
		}
	case "failed", "abandoned", "reversed":
		return &capitalpayment.ProviderResponse{Status: false, Title: "Payment", Message: orStr(reason, "Provider charge failed"), Code: capitalpayment.CodeDeclined}
	case "pending", "processing", "ongoing", "queued":
		return &capitalpayment.ProviderResponse{Status: false, Title: "Payment", Message: orStr(reason, "The payment is processing; Paystack confirms it later"), Code: capitalpayment.CodePending}
	}
	return &capitalpayment.ProviderResponse{Status: false, Title: "Payment", Message: orStr(reason, "Provider charge failed"), Code: orStr(status, capitalpayment.CodeDeclined)}
}

// do calls Paystack. A refused request (400, 404, with Paystack's message)
// settles the call and comes back as a refusal; no answer, and every other
// error status (401, 403, 409, 429, 5xx), come back as a *ProviderError.
func (p *Paystack) do(op, method, path string, body map[string]any) (map[string]any, *refusal, error) {
	var rdr io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, p.baseURL+path, rdr)
	if err != nil {
		return nil, nil, &capitalpayment.ProviderError{Provider: "paystack", Op: op, Err: err}
	}
	req.Header.Set("Authorization", "Bearer "+p.secretKey)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, nil, &capitalpayment.ProviderError{Provider: "paystack", Op: op, Err: err}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, nil, &capitalpayment.ProviderError{Provider: "paystack", Op: op, StatusCode: resp.StatusCode, Err: err}
	}
	if resp.StatusCode >= 400 {
		var e struct {
			Message string `json:"message"`
			Code    string `json:"code"`
		}
		_ = json.Unmarshal(raw, &e)
		if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusNotFound {
			return nil, &refusal{StatusCode: resp.StatusCode, Code: orStr(e.Code, capitalpayment.CodeInvalidRequest), Message: e.Message}, nil
		}
		msg := e.Message
		if msg == "" {
			msg = strings.TrimSpace(string(raw))
		}
		return nil, nil, &capitalpayment.ProviderError{Provider: "paystack", Op: op, StatusCode: resp.StatusCode, Code: e.Code, Message: msg}
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, nil, &capitalpayment.ProviderError{Provider: "paystack", Op: op, StatusCode: resp.StatusCode, Message: "unreadable answer", Err: err}
	}
	return out, nil, nil
}
