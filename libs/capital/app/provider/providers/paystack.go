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
	"github.com/thescaffold/gox-packages/libs/core/utils"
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
	return map[string]any{"reference": utils.Reference("PSK", 36)}, nil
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
