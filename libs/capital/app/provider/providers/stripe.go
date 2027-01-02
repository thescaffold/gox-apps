package providers

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"

	capitalpayment "github.com/thescaffold/gox-apps/libs/capital/app/payment"
	capitalprovider "github.com/thescaffold/gox-apps/libs/capital/app/provider"
)

// Stripe mirrors ntx-apps/libs/capital/src/api/provider/providers/stripe/stripe.service.ts.
// Uses Stripe's REST API directly (no SDK dependency) — endpoints accept
// form-encoded bodies and respond with JSON.
type Stripe struct {
	baseURL   string
	apiKey    string
	groupName string
	appName   string
	client    *http.Client
}

// NewStripe reads STR_BASE_URL / STR_SECRET_KEY / GROUP_NAME / APP_NAME from env.
// STR_BASE_URL defaults to https://api.stripe.com; tests point it at a stand-in.
func NewStripe() *Stripe {
	base := strings.TrimRight(os.Getenv("STR_BASE_URL"), "/")
	if base == "" {
		base = "https://api.stripe.com"
	}
	return &Stripe{
		baseURL:   base,
		apiKey:    os.Getenv("STR_SECRET_KEY"),
		groupName: os.Getenv("GROUP_NAME"),
		appName:   os.Getenv("APP_NAME"),
		client:    &http.Client{},
	}
}

func (s *Stripe) Name() string { return "stripe" }

// Init mirrors TS — finds-or-creates the Stripe customer, then opens a
// checkout session with off-session card capture for future charges.
func (s *Stripe) Init(firstName, lastName, email, userID, clientID, workspaceID string, amount float64, currency string) (map[string]any, error) {
	if amount < 50 {
		amount = 50 // Stripe minimum.
	}
	customerID, err := s.findOrCreateCustomer(email, firstName, lastName, userID, clientID, workspaceID)
	if err != nil {
		return nil, err
	}
	productName := strings.ToLower(fmt.Sprintf("%s %s subscription", s.groupName, s.appName))
	form := url.Values{}
	form.Set("customer", customerID)
	form.Set("mode", "payment")
	form.Set("ui_mode", "custom")
	form.Set("payment_method_types[0]", "card")
	form.Set("payment_intent_data[setup_future_usage]", "off_session")
	form.Set("adaptive_pricing[enabled]", "true")
	form.Set("line_items[0][price_data][currency]", currency)
	form.Set("line_items[0][price_data][product_data][name]", productName)
	form.Set("line_items[0][price_data][unit_amount]", fmt.Sprintf("%d", int(amount)))
	form.Set("line_items[0][quantity]", "1")
	form.Set("metadata[userId]", userID)
	form.Set("metadata[clientId]", clientID)
	form.Set("metadata["+capitalpayment.MetaProduct+"]", orStr(capitalpayment.ProductTag(clientID), clientID))
	form.Set("metadata[workspaceId]", workspaceID)
	resp, err := s.must("init", "POST", "/v1/checkout/sessions", form)
	if err != nil {
		return nil, err
	}
	id, _ := resp["id"].(string)
	secret, _ := resp["client_secret"].(string)
	return map[string]any{"reference": id, "secret": secret}, nil
}

// InitCheck opens a card check that charges nothing: Stripe Checkout in setup
// mode saves the card on the customer for off-session charges. Verify (and
// VerifyCheck) finish it. amount is not used. The customer is found by email
// (or created); InitCheckFor keeps one customer per workspace instead.
func (s *Stripe) InitCheck(firstName, lastName, email, userID, clientID, workspaceID string, amount float64, currency string) (map[string]any, error) {
	customerID, err := s.findOrCreateCustomer(email, firstName, lastName, userID, clientID, workspaceID)
	if err != nil {
		return nil, err
	}
	return s.checkSession(customerID, userID, clientID, workspaceID, currency)
}

// InitCheckFor is InitCheck on the customer the host keeps for the workspace.
// With customer "", or one Stripe no longer has (deleted in the dashboard), it
// creates a customer for the workspace; it never looks one up by email, so two
// workspaces with one billing email never share a customer or its cards.
func (s *Stripe) InitCheckFor(customer, firstName, lastName, email, userID, clientID, workspaceID string, amount float64, currency string) (map[string]any, error) {
	if customer != "" {
		out, err := s.checkSession(customer, userID, clientID, workspaceID, currency)
		if pe, ok := capitalpayment.IsProviderError(err); !ok || pe.Code != "resource_missing" {
			return out, err
		}
	}
	created, err := s.createCustomer(email, firstName, lastName, userID, clientID, workspaceID)
	if err != nil {
		return nil, err
	}
	return s.checkSession(created, userID, clientID, workspaceID, currency)
}

// checkSession opens a setup-mode Checkout session for customerID.
func (s *Stripe) checkSession(customerID, userID, clientID, workspaceID, currency string) (map[string]any, error) {
	form := url.Values{}
	form.Set("customer", customerID)
	form.Set("mode", "setup")
	form.Set("ui_mode", "custom")
	form.Set("currency", strings.ToLower(currency))
	form.Set("payment_method_types[0]", "card")
	form.Set("setup_intent_data[description]", strings.TrimSpace(strings.ToLower(fmt.Sprintf("%s %s card check", s.groupName, s.appName))))
	for k, v := range map[string]string{"userId": userID, "clientId": clientID, "workspaceId": workspaceID,
		capitalpayment.MetaProduct: orStr(capitalpayment.ProductTag(clientID), clientID)} {
		form.Set("metadata["+k+"]", v)
		form.Set("setup_intent_data[metadata]["+k+"]", v)
	}
	resp, err := s.must("init", "POST", "/v1/checkout/sessions", form)
	if err != nil {
		return nil, err
	}
	id, _ := resp["id"].(string)
	secret, _ := resp["client_secret"].(string)
	return map[string]any{"reference": id, "secret": secret, "check": capitalpayment.CheckSetup, "customer": customerID}, nil
}

// VerifyCheck finishes a card check: Verify reads setup-mode sessions, and a
// setup-mode check took nothing, so there is nothing to give back.
func (s *Stripe) VerifyCheck(userID, clientID, workspaceID, reference string, amount float64, currency string) (*capitalpayment.ProviderResponse, error) {
	return s.Verify(userID, clientID, workspaceID, reference, amount, currency)
}

// Verify mirrors TS — retrieves the checkout session, validates status +
// payment_status + amount, then lists the customer's payment methods so
// each card surfaces as a Provider row. A setup-mode session (InitCheck) is
// verified by its SetupIntent instead, and answers with the card it saved.
func (s *Stripe) Verify(userID, clientID, workspaceID, reference string, amount float64, currency string) (*capitalpayment.ProviderResponse, error) {
	session, refused, err := s.do("verify", "GET", "/v1/checkout/sessions/"+url.PathEscape(reference)+"?expand%5B%5D=setup_intent.payment_method", nil)
	if err != nil {
		return nil, err
	}
	if refused != nil {
		return refused.response("Charge verification failed: "), nil
	}
	status, _ := session["status"].(string)
	switch status {
	case "expired":
		return &capitalpayment.ProviderResponse{Status: false, Title: "Payment", Message: "Charge verification request failed. Payment session expired", Code: "expired"}, nil
	case "open":
		return &capitalpayment.ProviderResponse{Status: false, Title: "Payment", Message: "Charge verification incomplete, Complete payment or try again", Code: "open"}, nil
	}
	id, _ := session["id"].(string)
	if id != reference {
		return &capitalpayment.ProviderResponse{Status: false, Title: "Payment", Message: "Charge verification failed. Invalid transaction reference"}, nil
	}
	if mode, _ := session["mode"].(string); mode == "setup" {
		return s.verifySetup(session)
	}
	paymentStatus, _ := session["payment_status"].(string)
	if status != "complete" || paymentStatus != "paid" {
		return &capitalpayment.ProviderResponse{Status: false, Title: "Payment", Message: "Payment verification was not successful", Code: paymentStatus}, nil
	}
	amountTotal, _ := session["amount_total"].(float64)
	if amountTotal < amount {
		return &capitalpayment.ProviderResponse{Status: false, Title: "Payment", Message: "The amount paid is less than the expected amount"}, nil
	}
	customerDetails, _ := session["customer_details"].(map[string]any)
	email, _ := customerDetails["email"].(string)
	custResp, err := s.must("verify", "GET", "/v1/customers?email="+url.QueryEscape(email)+"&limit=1", nil)
	if err != nil {
		return nil, err
	}
	custData, _ := custResp["data"].([]any)
	if len(custData) != 1 {
		return &capitalpayment.ProviderResponse{Status: false, Title: "Payment", Message: "Something went wrong, please try again or contact support"}, nil
	}
	cust, _ := custData[0].(map[string]any)
	customerID, _ := cust["id"].(string)
	pmResp, err := s.must("verify", "GET", "/v1/customers/"+url.PathEscape(customerID)+"/payment_methods?type=card&limit=10", nil)
	if err != nil {
		return nil, err
	}
	pmData, _ := pmResp["data"].([]any)
	sessionCurrency, _ := session["currency"].(string)
	cards := make([]capitalpayment.CardLinkData, 0, len(pmData))
	for _, pm := range pmData {
		m, _ := pm.(map[string]any)
		if card, ok := stripeCard(m, email, customerID, sessionCurrency); ok {
			cards = append(cards, card)
		}
	}
	return &capitalpayment.ProviderResponse{
		Status: true, Title: "Payment", Message: "Payment successfully verified",
		Data: cards,
	}, nil
}

// verifySetup reads a completed setup-mode session: its SetupIntent must have
// succeeded, and its payment method is the saved card.
func (s *Stripe) verifySetup(session map[string]any) (*capitalpayment.ProviderResponse, error) {
	fail := func(msg, code string) (*capitalpayment.ProviderResponse, error) {
		return &capitalpayment.ProviderResponse{Status: false, Title: "Card", Message: msg, Code: code}, nil
	}
	if status, _ := session["status"].(string); status != "complete" {
		return fail("Card check incomplete, complete it or try again", status)
	}
	si, _ := session["setup_intent"].(map[string]any)
	if si == nil {
		id := stripeID(session["setup_intent"])
		if id == "" {
			return fail("The card check saved no card", "")
		}
		var err error
		if si, err = s.must("verify", "GET", "/v1/setup_intents/"+url.PathEscape(id)+"?expand%5B%5D=payment_method", nil); err != nil {
			return nil, err
		}
	}
	if status, _ := si["status"].(string); status != "succeeded" {
		msg, code := "The card was not confirmed", status
		if last, _ := si["last_setup_error"].(map[string]any); last != nil {
			e := stripeErrorOf(last)
			msg, code = orStr(e.Message, msg), orStr(e.DeclineCode, orStr(e.Code, code))
		}
		return fail(msg, code)
	}
	pm, _ := si["payment_method"].(map[string]any)
	if pm == nil {
		id := stripeID(si["payment_method"])
		if id == "" {
			return fail("The card check saved no card", "")
		}
		var err error
		if pm, err = s.must("verify", "GET", "/v1/payment_methods/"+url.PathEscape(id), nil); err != nil {
			return nil, err
		}
	}
	customerID := orStr(stripeID(session["customer"]), orStr(stripeID(si["customer"]), stripeID(pm["customer"])))
	details, _ := session["customer_details"].(map[string]any)
	email, _ := details["email"].(string)
	if email == "" {
		email, _ = session["customer_email"].(string)
	}
	if email == "" {
		billing, _ := pm["billing_details"].(map[string]any)
		email, _ = billing["email"].(string)
	}
	currency, _ := session["currency"].(string)
	card, ok := stripeCard(pm, email, customerID, currency)
	if !ok {
		return fail("The saved payment method is not a card", "")
	}
	return &capitalpayment.ProviderResponse{
		Status: true, Title: "Card", Message: "Card successfully verified",
		Data: []capitalpayment.CardLinkData{card},
	}, nil
}

// stripeID is the id of an object Stripe sent either expanded or as its id.
func stripeID(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case map[string]any:
		id, _ := x["id"].(string)
		return id
	}
	return ""
}

// stripeCard is a card payment method (pm_…) as a card-link row.
func stripeCard(pm map[string]any, email, customerID, currency string) (capitalpayment.CardLinkData, bool) {
	card, _ := pm["card"].(map[string]any)
	if card == nil {
		return capitalpayment.CardLinkData{}, false
	}
	fingerprint, _ := card["fingerprint"].(string)
	pmID, _ := pm["id"].(string)
	country, _ := card["country"].(string)
	return capitalpayment.CardLinkData{
		Type:      "card",
		Signature: fingerprint,
		Email:     email,
		Token:     pmID,
		Country:   country,
		Meta: map[string]any{
			"first6":     card["brand"],
			"last4":      card["last4"],
			"country":    country,
			"type":       card["networks"],
			"expiry":     joinExpiry(card["exp_month"], card["exp_year"]),
			"issuer":     card["issuer"],
			"customerId": customerID,
			"currency":   currency,
		},
	}, true
}

// Charge mirrors TS — creates a confirmed off-session PaymentIntent for the
// stored customer + payment method, under an Idempotency-Key (chargeKey), so
// a retry with the same reference and card charges once. A decline (Stripe's 402 card_error, or a
// PaymentIntent left needing a payment method) comes back as Status false with
// Stripe's message and decline_code; no answer comes back as an error.
func (s *Stripe) Charge(provider *capitalprovider.Provider, userID, clientID, workspaceID, reference string, amount float64, currency string) (*capitalpayment.ProviderResponse, error) {
	if provider == nil {
		return &capitalpayment.ProviderResponse{Status: false, Title: "Payment", Message: "No card to charge", Code: capitalpayment.CodeInvalidRequest}, nil
	}
	customerID := customerOf(provider)
	form := url.Values{}
	form.Set("amount", fmt.Sprintf("%d", int(amount)))
	form.Set("currency", provider.Currency)
	form.Set("customer", customerID)
	form.Set("receipt_email", deref(provider.Email))
	form.Set("payment_method", deref(provider.Token))
	form.Set("off_session", "true")
	form.Set("confirm", "true")
	form.Set("metadata[userId]", userID)
	form.Set("metadata[clientId]", clientID)
	form.Set("metadata["+capitalpayment.MetaProduct+"]", orStr(capitalpayment.ProductTag(clientID), clientID))
	form.Set("metadata[workspaceId]", workspaceID)
	form.Set("metadata[reference]", reference)
	resp, refused, err := s.do("charge", "POST", "/v1/payment_intents", form, chargeKey(reference, deref(provider.Token)))
	if err != nil {
		return nil, err
	}
	if refused != nil {
		return refused.response(""), nil
	}
	return stripeOutcome(resp, reference, amount), nil
}

// Settled reads what became of the charge of reference, among the payments of card's customer;
// (nil, nil) when Stripe has none. An Idempotency-Key answers a repeated charge for a day only, and
// not at all for another card, so a charge that may have been taken is read, never sent again.
func (s *Stripe) Settled(card *capitalprovider.Provider, reference string, amount float64, currency string) (*capitalpayment.ProviderResponse, error) {
	customer := customerOf(card)
	if customer == "" {
		return nil, nil // nothing to look it up by: sent again, the Idempotency-Key covers the same card for a day
	}
	resp, err := s.must("charge", "GET", "/v1/payment_intents?limit=100&customer="+url.QueryEscape(customer), nil)
	if err != nil {
		return nil, err
	}
	list, _ := resp["data"].([]any)
	var found *capitalpayment.ProviderResponse
	for _, v := range list { // newest first
		pi, _ := v.(map[string]any)
		meta, _ := pi["metadata"].(map[string]any)
		if got, _ := meta["reference"].(string); got != reference {
			continue
		}
		out := stripeOutcome(pi, reference, amount)
		if out.Status {
			return out, nil // one that was paid settles it, whatever the others say
		}
		if found == nil || out.Code == capitalpayment.CodePending {
			found = out
		}
	}
	return found, nil
}

// customerOf is the Stripe customer a saved card is on.
func customerOf(card *capitalprovider.Provider) string {
	if card == nil || card.Meta == nil {
		return ""
	}
	var meta map[string]any
	_ = json.Unmarshal(card.Meta, &meta)
	id, _ := meta["customerId"].(string)
	return id
}

// stripeOutcome reads a PaymentIntent's status.
func stripeOutcome(resp map[string]any, reference string, amount float64) *capitalpayment.ProviderResponse {
	status, _ := resp["status"].(string)
	switch status {
	case "succeeded":
		return &capitalpayment.ProviderResponse{
			Status: true, Title: "Payment", Message: "Provider charge successful",
			Data: map[string]any{"reference": reference, "amount": amount},
		}
	case "processing":
		return &capitalpayment.ProviderResponse{Status: false, Title: "Payment", Message: "The payment is processing; Stripe confirms it later", Code: capitalpayment.CodePending}
	}
	out := &capitalpayment.ProviderResponse{Status: false, Title: "Payment", Message: "Provider charge failed", Code: status}
	if last, _ := resp["last_payment_error"].(map[string]any); last != nil {
		e := stripeErrorOf(last)
		out.Message, out.Code = orStr(e.Message, out.Message), orStr(e.DeclineCode, orStr(e.Code, out.Code))
	} else if status == "requires_action" {
		out.Message = "The card needs the cardholder to authenticate the payment"
	}
	return out
}

func (s *Stripe) findOrCreateCustomer(email, firstName, lastName, userID, clientID, workspaceID string) (string, error) {
	resp, err := s.must("init", "GET", "/v1/customers?email="+url.QueryEscape(email)+"&limit=1", nil)
	if err != nil {
		return "", err
	}
	if data, _ := resp["data"].([]any); len(data) == 1 {
		c, _ := data[0].(map[string]any)
		id, _ := c["id"].(string)
		return id, nil
	}
	return s.createCustomer(email, firstName, lastName, userID, clientID, workspaceID)
}

// createCustomer creates a Stripe customer, with the workspace in its metadata.
func (s *Stripe) createCustomer(email, firstName, lastName, userID, clientID, workspaceID string) (string, error) {
	form := url.Values{}
	form.Set("name", strings.TrimSpace(firstName+" "+lastName))
	form.Set("email", email)
	form.Set("metadata[userId]", userID)
	form.Set("metadata[clientId]", clientID)
	form.Set("metadata["+capitalpayment.MetaProduct+"]", orStr(capitalpayment.ProductTag(clientID), clientID))
	form.Set("metadata[workspaceId]", workspaceID)
	created, err := s.must("init", "POST", "/v1/customers", form)
	if err != nil {
		return "", err
	}
	id, _ := created["id"].(string)
	if id == "" {
		return "", &capitalpayment.ProviderError{Provider: "stripe", Op: "init", StatusCode: http.StatusOK, Message: "no customer id in Stripe's answer"}
	}
	return id, nil
}

// chargeKey is a charge's Idempotency-Key: the reference and the card. Stripe
// answers a request that repeats a key (a retry after a lost answer) with the
// first request's result instead of charging again, for 24 hours. The card is
// part of the key because PaymentService tries the owner's next card under
// the same reference after a decline, and Stripe keeps the decline as that
// key's result. Empty without a reference: no key.
func chargeKey(reference, card string) string {
	if reference == "" {
		return ""
	}
	key := reference + ":" + card
	if len(key) > 255 { // Stripe's limit
		sum := sha256.Sum256([]byte(key))
		key = hex.EncodeToString(sum[:])
	}
	return key
}

// stripeError is the error object of Stripe's error responses (and a
// PaymentIntent's last_payment_error).
type stripeError struct {
	Type        string `json:"type"`
	Code        string `json:"code"`
	DeclineCode string `json:"decline_code"`
	Message     string `json:"message"`
}

func stripeErrorOf(m map[string]any) stripeError {
	b, _ := json.Marshal(m)
	var e stripeError
	_ = json.Unmarshal(b, &e)
	return e
}

// refusal is a provider's answer that settles a call without doing it: a
// declined card or a refused request. Nothing was taken.
type refusal struct {
	StatusCode int
	Code       string
	Message    string
}

func (r *refusal) response(prefix string) *capitalpayment.ProviderResponse {
	msg := r.Message
	if msg == "" {
		msg = "The provider refused the request"
	}
	return &capitalpayment.ProviderResponse{Status: false, Title: "Payment", Message: prefix + msg, Code: r.Code}
}

// StripeAPIVersion is the Stripe API version every call names (Stripe-Version), whatever the
// account's default: the card check's Checkout session (ui_mode custom) needs Basil or later, and an
// account left on an older default refused it (Origine's go-live, 2026-12-07). The browser's
// Stripe.js must be the same release (https://js.stripe.com/basil/stripe.js).
const StripeAPIVersion = "2025-03-31.basil"

// do calls Stripe. A card error (402) and a refused request (400, 404:
// invalid_request_error) settle the call and come back as a refusal; no answer,
// and every other error status (401, 403, 409, 429, 5xx, idempotency_error),
// come back as a *ProviderError.
func (s *Stripe) do(op, method, path string, form url.Values, idempotencyKey ...string) (map[string]any, *refusal, error) {
	return s.doAs("", op, method, path, form, idempotencyKey...)
}

// doAs is do on a connected account (Stripe-Account); "" is the key's own.
func (s *Stripe) doAs(account, op, method, path string, form url.Values, idempotencyKey ...string) (map[string]any, *refusal, error) {
	var body io.Reader
	if form != nil && method != "GET" {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequest(method, s.baseURL+path, body)
	if err != nil {
		return nil, nil, &capitalpayment.ProviderError{Provider: "stripe", Op: op, Err: err}
	}
	req.SetBasicAuth(s.apiKey, "")
	req.Header.Set("Stripe-Version", StripeAPIVersion)
	if account != "" {
		req.Header.Set("Stripe-Account", account)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if len(idempotencyKey) > 0 && idempotencyKey[0] != "" {
		req.Header.Set("Idempotency-Key", idempotencyKey[0])
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, nil, &capitalpayment.ProviderError{Provider: "stripe", Op: op, Err: err}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, nil, &capitalpayment.ProviderError{Provider: "stripe", Op: op, StatusCode: resp.StatusCode, Err: err}
	}
	if resp.StatusCode >= 400 {
		var env struct {
			Error stripeError `json:"error"`
		}
		_ = json.Unmarshal(raw, &env)
		e := env.Error
		switch {
		case resp.StatusCode == http.StatusPaymentRequired || e.Type == "card_error":
			return nil, &refusal{StatusCode: resp.StatusCode, Code: orStr(e.DeclineCode, orStr(e.Code, capitalpayment.CodeDeclined)), Message: e.Message}, nil
		case (resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusNotFound) && e.Type == "invalid_request_error":
			return nil, &refusal{StatusCode: resp.StatusCode, Code: orStr(e.Code, capitalpayment.CodeInvalidRequest), Message: e.Message}, nil
		}
		msg := e.Message
		if msg == "" {
			msg = strings.TrimSpace(string(raw))
		}
		return nil, nil, &capitalpayment.ProviderError{Provider: "stripe", Op: op, StatusCode: resp.StatusCode, Code: orStr(e.Code, e.Type), Message: msg}
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, nil, &capitalpayment.ProviderError{Provider: "stripe", Op: op, StatusCode: resp.StatusCode, Message: "unreadable answer", Err: err}
	}
	return out, nil, nil
}

// must is do for calls where a refusal is the host's error too (creating a
// customer or a session, listing cards).
func (s *Stripe) must(op, method, path string, form url.Values) (map[string]any, error) {
	out, refused, err := s.do(op, method, path, form)
	if err != nil {
		return nil, err
	}
	if refused != nil {
		return nil, &capitalpayment.ProviderError{Provider: "stripe", Op: op, StatusCode: refused.StatusCode, Code: refused.Code, Message: refused.Message}
	}
	return out, nil
}

var _ capitalpayment.CustomerCardChecker = (*Stripe)(nil)

var (
	_ capitalpayment.ChargeReader = (*Stripe)(nil)
	_ capitalpayment.ChargeReader = (*Paystack)(nil)
	_ capitalpayment.Opener       = (*Paystack)(nil)
)

func orStr(s, or string) string {
	if s == "" {
		return or
	}
	return s
}
