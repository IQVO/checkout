package customerordering_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/IQVO/checkout/internal/adapters/outbound/customerordering"
	"github.com/IQVO/checkout/internal/adapters/outbound/customerpayments"
	"github.com/IQVO/checkout/internal/adapters/outbound/deliverypromise"
	"github.com/IQVO/checkout/internal/adapters/outbound/pricing"
	"github.com/IQVO/checkout/internal/adapters/outbound/shoppingcart"
	"github.com/IQVO/checkout/internal/application/exchange"
)

// A sibling answer that cannot be decoded ends up in logs and spans through the
// gateway's error, so that error never quotes the answer's values.
func TestUndecodableSiblingAnswersAreNotQuoted(t *testing.T) {
	ctx := context.Background()
	const badTime, badNumber = `{"expiresAt":"s3cret"}`, `{"totalMinor":98765.4321,"version":98765.4321}`
	calls := map[string]struct {
		status int
		body   string
		call   func(url string) error
	}{
		"ordering conflict": {http.StatusConflict, `{"type":"/problems/offer-not-quotable","requotedOffers":[{"expiresAt":"s3cret"}]}`, func(u string) error {
			_, err := customerordering.New(u, nil).Place(ctx, "s", []byte("{}"))
			return err
		}},
		"payments": {http.StatusCreated, badNumber, func(u string) error {
			_, err := customerpayments.New(u, nil).Authorize(ctx, "k", exchange.AuthorizeRequest{})
			return err
		}},
		"promise": {http.StatusOK, badTime, func(u string) error {
			_, err := deliverypromise.New(u, nil).GetOffer(ctx, "o")
			return err
		}},
		"pricing": {http.StatusCreated, badTime, func(u string) error {
			_, err := pricing.New(u, nil).IssueQuote(ctx, "k", exchange.QuoteRequest{})
			return err
		}},
		"cart": {http.StatusOK, badNumber, func(u string) error {
			_, err := shoppingcart.New(u, nil).GetCart(ctx, "c")
			return err
		}},
	}
	for name, c := range calls {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(c.status)
				_, _ = w.Write([]byte(c.body))
			}))
			defer srv.Close()
			err := c.call(srv.URL)
			if err == nil {
				t.Fatal("the answer must not decode")
			}
			if strings.Contains(err.Error(), "s3cret") || strings.Contains(err.Error(), "98765") {
				t.Errorf("value quoted: %v", err)
			}
		})
	}
}
