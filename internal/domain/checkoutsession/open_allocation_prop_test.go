package checkoutsession_test

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"pgregory.net/rapid"

	cs "github.com/IQVO/checkout/internal/domain/checkoutsession"
	"github.com/IQVO/checkout/internal/domain/shared"
)

// Class B properties of the OpenSession factory: the cart numbering (gap S1), the H3 offer
// pre-check and the allocation of the quote total over the shipment groups (the amounts sent to
// customer-payments). They are stated as Hughes postconditions and invariants, not as the
// allocation algorithm: the shares sum to the total exactly, each group gets its own items and
// delivery charge plus its floor share of the tax (pro-rata by base, remainder to group 1), and
// any one broken sibling answer is refused with its documented error and opens nothing.

// aoCart is a generated valid OpenInput plus what the generator knows about it.
type aoCart struct {
	in    cs.OpenInput
	bases []int64 // items + delivery per group, in group order
	tax   int64
}

func aoDraw(t *rapid.T) aoCart {
	n := rapid.IntRange(1, 6).Draw(t, "lines")
	k := rapid.IntRange(1, n).Draw(t, "groups")
	in := cs.OpenInput{ID: "sess-1", ShopperID: "shopper-1", ShipToAddressID: "addr-1"}
	in.Cart = cs.CartSnapshot{CartID: "cart-1", Version: rapid.Int64Range(1, 3).Draw(t, "version"), Ready: true}
	in.Quote = cs.PriceQuote{QuoteID: "quote-1", Currency: "EUR", ExpiresAt: t0.Add(time.Minute)}
	amounts := rapid.SampledFrom([]int64{0, 1, 7, 999, 100000})
	totals := map[string]int64{}
	for i := range n {
		item := fmt.Sprintf("ITEM-%d", i)
		in.Cart.Lines = append(in.Cart.Lines, cs.CartLine{CatalogItemID: item, Quantity: rapid.SampledFrom([]int{1, 2, cs.MaxQuantity}).Draw(t, "qty")})
		totals[item] = amounts.Draw(t, "lineTotal")
		in.Quote.Lines = append(in.Quote.Lines, cs.QuoteLine{CatalogItemID: item, LineTotalMinor: totals[item]})
	}
	// lines go to groups in order; every group gets at least one line
	owner := make([]int, n)
	for i := range owner {
		owner[i] = min(i, k-1)
		if i >= k {
			owner[i] = rapid.IntRange(0, k-1).Draw(t, "owner")
		}
	}
	ao := aoCart{bases: make([]int64, k), tax: amounts.Draw(t, "tax")}
	for g := range k {
		offer := fmt.Sprintf("offer-%d", g)
		in.Cart.Groups = append(in.Cart.Groups, cs.CartGroup{GroupNo: 2*g + 1, OfferID: offer, Tier: cs.TierStandard})
		in.Offers = append(in.Offers, cs.OfferStatus{OfferID: offer, Quoted: true, ExpiresAt: t0.Add(cs.OfferMargin + time.Nanosecond)})
		charge := amounts.Draw(t, "charge")
		in.Quote.Charges = append(in.Quote.Charges, cs.QuoteCharge{GroupNo: 2*g + 1, ChargeMinor: charge})
		ao.bases[g] = charge
	}
	for i, g := range owner {
		in.Cart.Groups[g].LineNos = append(in.Cart.Groups[g].LineNos, i+1)
		ao.bases[g] += totals[in.Cart.Lines[i].CatalogItemID]
	}
	in.Quote.TaxMinor = ao.tax
	in.Quote.TotalMinor = ao.tax
	for _, b := range ao.bases {
		in.Quote.TotalMinor += b
	}
	ao.in = in
	return ao
}

// TestPropOpenAllocationSumsToTheQuoteTotal: for any valid cart, the session numbers its lines 1..n
// in cart order, keeps the groups in order, and allocates the total exactly with pro-rata tax shares.
func TestPropOpenAllocationSumsToTheQuoteTotal(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		ao := aoDraw(t)
		s, err := cs.Open(ao.in, t0)
		if err != nil {
			t.Fatalf("Open refused a valid cart: %v", err)
		}
		for i, l := range s.Lines() {
			if l.LineNo != i+1 || l.CatalogItemID != ao.in.Cart.Lines[i].CatalogItemID || l.Quantity != ao.in.Cart.Lines[i].Quantity {
				t.Fatalf("line %d = %+v", i, l)
			}
		}
		aoCheckShares(t, ao, s.Groups(), s.TotalMinor())
	})
}

func aoCheckShares(t *rapid.T, ao aoCart, groups []cs.Group, total int64) {
	var sumBase, sum, given int64
	for _, b := range ao.bases {
		sumBase += b
	}
	for g, grp := range groups {
		if grp.GroupNo != ao.in.Cart.Groups[g].GroupNo || len(grp.LineNos) != len(ao.in.Cart.Groups[g].LineNos) {
			t.Fatalf("group %d = %+v", g, grp)
		}
		share := grp.AmountMinor - ao.bases[g]
		sum += grp.AmountMinor
		if g == 0 {
			continue
		}
		given += share
		// floor share: share*sumBase <= tax*base < (share+1)*sumBase; nothing when every base is zero
		if sumBase == 0 && share != 0 || sumBase > 0 && (share*sumBase > ao.tax*ao.bases[g] || (share+1)*sumBase <= ao.tax*ao.bases[g]) {
			t.Fatalf("group %d: share %d of tax %d is not the floor of base %d / %d", g, share, ao.tax, ao.bases[g], sumBase)
		}
	}
	if first := groups[0].AmountMinor - ao.bases[0]; first != ao.tax-given || first < 0 {
		t.Fatalf("group 1 gets %d, want the rest of the tax %d", first, ao.tax-given)
	}
	if sum != total || total != ao.in.Quote.TotalMinor {
		t.Fatalf("allocations sum to %d, session total %d, quote total %d", sum, total, ao.in.Quote.TotalMinor)
	}
}

// aoFaults are single broken sibling answers and the error each must produce.
var aoFaults = []struct {
	name  string
	want  error
	apply func(in *cs.OpenInput)
}{
	{"cart not ready", cs.ErrCartNotCheckoutReady, func(in *cs.OpenInput) { in.Cart.Ready = false }},
	{"cart version 0", shared.ErrValidation, func(in *cs.OpenInput) { in.Cart.Version = 0 }},
	{"quantity 0", shared.ErrValidation, func(in *cs.OpenInput) { in.Cart.Lines[0].Quantity = 0 }},
	{"quantity over the max", shared.ErrValidation, func(in *cs.OpenInput) { in.Cart.Lines[0].Quantity = cs.MaxQuantity + 1 }},
	{"offer expires within the margin", cs.ErrOfferNotQuotable, func(in *cs.OpenInput) { in.Offers[0].ExpiresAt = t0.Add(cs.OfferMargin) }},
	{"offer not quoted", cs.ErrOfferNotQuotable, func(in *cs.OpenInput) { in.Offers[len(in.Offers)-1].Quoted = false }},
	{"no offer status", cs.ErrContractViolation, func(in *cs.OpenInput) { in.Offers = in.Offers[1:] }},
	{"group out of order", cs.ErrContractViolation, func(in *cs.OpenInput) { in.Cart.Groups[0].GroupNo = 0 }},
	{"line grouped twice", cs.ErrContractViolation, func(in *cs.OpenInput) {
		// the twice-grouped line is free, so the totals still add up and only the partition check can refuse it
		n := in.Cart.Groups[0].LineNos[0]
		in.Quote.TotalMinor -= in.Quote.Lines[n-1].LineTotalMinor
		in.Quote.Lines[n-1].LineTotalMinor = 0
		in.Cart.Groups[0].LineNos = append(in.Cart.Groups[0].LineNos, n)
	}},
	{"unknown line", cs.ErrContractViolation, func(in *cs.OpenInput) { in.Cart.Groups[0].LineNos[0] = len(in.Cart.Lines) + 1 }},
	{"total off by one", cs.ErrContractViolation, func(in *cs.OpenInput) { in.Quote.TotalMinor++ }},
	{"negative charge", cs.ErrContractViolation, func(in *cs.OpenInput) { in.Quote.Charges[0].ChargeMinor = -1 }},
	{"currency lower case", cs.ErrContractViolation, func(in *cs.OpenInput) { in.Quote.Currency = "eUR" }},
	{"line not priced", cs.ErrContractViolation, func(in *cs.OpenInput) { in.Quote.Lines[0].CatalogItemID = "ITEM-X" }},
	{"quote already expired", shared.ErrValidation, func(in *cs.OpenInput) { in.Quote.ExpiresAt = t0 }},
	{"no shopper", shared.ErrValidation, func(in *cs.OpenInput) { in.ShopperID = "" }},
}

// TestPropOpenRefusesOneBrokenAnswer: any one broken input is refused with its documented error and
// opens no session; the same cart without the fault opens.
func TestPropOpenRefusesOneBrokenAnswer(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		ao := aoDraw(t)
		f := rapid.SampledFrom(aoFaults).Draw(t, "fault")
		f.apply(&ao.in)
		s, err := cs.Open(ao.in, t0)
		if !errors.Is(err, f.want) || s != nil {
			t.Fatalf("%s: Open = %v, %v; want %v and no session", f.name, s, err, f.want)
		}
	})
}
