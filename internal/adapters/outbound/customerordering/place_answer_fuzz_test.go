package customerordering_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/IQVO/checkout/internal/adapters/outbound/customerordering"
	"github.com/IQVO/checkout/internal/application/exchange"
	"github.com/IQVO/checkout/internal/application/ports"
)

// fzAnswer is a RoundTripper that answers every request with one fixed status and body: no
// listener, so the target stays fast and deterministic.
type fzAnswer struct {
	status int
	body   []byte
}

func (a fzAnswer) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: a.status, Header: http.Header{"Content-Type": {"application/problem+json"}},
		Body: io.NopCloser(bytes.NewReader(a.body))}, nil
}

var fzStatuses = []int{200, 201, 400, 409, 422, 404, 500, 503}

// FuzzPlaceAnswerIsClassified: whatever customer-ordering answers (any status of the contract,
// any bytes), Place never panics and classifies the answer as the adapter documents: a 2xx with an
// orderId is placed, a 409 with a definitive slug is a requote whose offers carry ISO dates and a
// UTC expiry, a 400/422 is a rejection, and everything else (an undecodable answer included) is the
// unknown outcome ErrOrderingUnavailable with no outcome, so the semantic lock holds.
func FuzzPlaceAnswerIsClassified(f *testing.F) {
	f.Add(uint8(1), []byte(`{"orderId":"order-7"}`))
	f.Add(uint8(0), []byte(`{}`))
	f.Add(uint8(3), []byte(`{"type":"/problems/offer-not-quotable","requotedOffers":[{"groupNo":1,"offerId":"o9","tier":"SAME_DAY","deliverByEarliest":"2026-10-26T08:00:00Z","deliverByLatest":"2026-10-27T20:00:00Z","expiresAt":"2026-10-25T12:00:00+02:00","timeZone":"America/Sao_Paulo"}]}`))
	f.Add(uint8(3), []byte(`{"type":"/problems/book-closed","requotedOffers":[{"timeZone":"Nowhere/Else"}]}`))
	f.Add(uint8(3), []byte(`{"type":"/problems/idempotency-key-reused"}`))
	f.Add(uint8(4), []byte(`{"type":"/problems/validation-failed","detail":"x"}`))
	f.Add(uint8(7), []byte(``))
	f.Fuzz(func(t *testing.T, pick uint8, body []byte) {
		status := fzStatuses[int(pick)%len(fzStatuses)]
		g := customerordering.New("http://ordering.test", &http.Client{Transport: fzAnswer{status: status, body: body}})
		out, err := g.Place(context.Background(), "sess-1", []byte(`{}`))
		if err != nil {
			if !errors.Is(err, ports.ErrOrderingUnavailable) || out.Kind != 0 {
				t.Fatalf("%d %q: error %v with outcome %+v, want ErrOrderingUnavailable and no outcome", status, body, err, out)
			}
			if status == 400 || status == 422 {
				t.Fatalf("%d is a definitive rejection, got the unknown outcome %v", status, err)
			}
			return
		}
		fzCheckOutcome(t, status, body, out)
	})
}

func fzCheckOutcome(t *testing.T, status int, body []byte, out exchange.PlaceOutcome) {
	t.Helper()
	switch {
	case status/100 == 2:
		var o struct {
			OrderID string `json:"orderId"`
		}
		if json.Unmarshal(body, &o) != nil || out.Kind != exchange.OutcomePlaced || out.OrderID == "" || out.OrderID != o.OrderID {
			t.Fatalf("%d %q: outcome %+v, want placed with the answered orderId", status, body, out)
		}
	case status == 409:
		if out.Kind != exchange.OutcomeRequote {
			t.Fatalf("409 %q: outcome %+v, want a requote", body, out)
		}
		fzCheckOffers(t, body, out)
	case status == 400 || status == 422:
		if out.Kind != exchange.OutcomeRejected {
			t.Fatalf("%d %q: outcome %+v, want a rejection", status, body, out)
		}
	default:
		t.Fatalf("%d %q: outcome %+v without an error, want the unknown outcome", status, body, out)
	}
}

func fzCheckOffers(t *testing.T, body []byte, out exchange.PlaceOutcome) {
	t.Helper()
	for _, o := range out.Offers {
		_, e1 := time.Parse(time.DateOnly, o.DeliverByEarliest)
		_, e2 := time.Parse(time.DateOnly, o.DeliverByLatest)
		if e1 != nil || e2 != nil || o.ExpiresAt.Location() != time.UTC {
			t.Fatalf("409 %q: requoted offer %+v is not ISO dates and a UTC expiry", body, o)
		}
	}
}
