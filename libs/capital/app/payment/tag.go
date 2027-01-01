package payment

import (
	"regexp"
	"strings"

	"github.com/google/uuid"
	"github.com/thescaffold/gox-packages/libs/core/utils"
)

// Several products share one account at each provider, so every payment says which product it is
// for, in two places: its custom data (MetaProduct, sent by the providers) and its reference,
// "<product>-<kind>-<id>", which is what Paystack's transaction list can be searched by. The
// product is the client name the host gives its providers ("envelope").

// MetaProduct is the key of the product in a payment's custom data.
const MetaProduct = "product"

// Kinds of payment, as a reference names them.
const (
	KindBudget = "bud" // a budget charge (budget/collect)
	KindCheck  = "chk" // a card check
	KindPay    = "pay" // a payment the browser makes: into a wallet, or Init
)

var productName = regexp.MustCompile(`^[a-z][a-z0-9]{1,23}$`)

// ProductTag is client as a tag: lower case, letters and digits. "" when client is not a product's
// name (a host may pass an id).
func ProductTag(client string) string {
	c := strings.ToLower(strings.TrimSpace(client))
	if !productName.MatchString(c) {
		return ""
	}
	return c
}

// NewReference is a new payment's reference: "<product>-<kind>-<id>". For a client that is not a
// product's name it is fallback and an id, as references were before. Paystack takes letters,
// digits, "-", "." and "=" in a reference, nothing else.
func NewReference(client, kind, fallback string) string {
	tag := ProductTag(client)
	if tag == "" {
		return utils.Reference(fallback, 36)
	}
	return tag + "-" + kind + "-" + strings.ReplaceAll(uuid.NewString(), "-", "")
}
