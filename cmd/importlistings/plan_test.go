package main

import (
	"strings"
	"testing"

	"github.com/atharva-ng/crunch/internal/warehousehub/domain"
)

func planFor(t *testing.T, cells map[string]string) planRow {
	t.Helper()
	head := append([]string{}, requiredColumns...)
	head = append(head, "Source File")
	vals := make([]string, len(head))
	for i, h := range head {
		vals[i] = cells[h]
	}
	plan, err := makePlan(head, [][]string{vals})
	if err != nil {
		t.Fatal(err)
	}
	return plan[0]
}

func TestRentRules(t *testing.T) {
	cases := []struct {
		name  string
		cells map[string]string
		basis string
		paise int64
		empty bool
	}{
		{"per sq ft, no period = per month", map[string]string{"Rate (Rs/SqFt)": "24", "Rent / Commercials (Display)": "₹24/sqft"}, domain.BasisPerSqftMonth, 2400, false},
		{"₹0 = empty", map[string]string{"Rate (Rs/SqFt)": "0", "Rent / Commercials (Display)": "₹0/sqft"}, "", 0, true},
		{"blank = empty", map[string]string{}, "", 0, true},
		{"per container per week kept", map[string]string{"Rate (Rs/SqFt)": "4600", "Rent Per Container Week (Rs)": "4600", "Rent / Commercials (Display)": "₹4600/cont/wk", "Rent Unit": "week"}, domain.BasisPerContainerWeek, 460000, false},
		{"per sq m per week kept", map[string]string{"Rate (Rs/SqFt)": "110", "Rent Per SqM Week (Rs)": "110", "Rent / Commercials (Display)": "₹110/sqm/wk"}, domain.BasisPerSqmWeek, 11000, false},
		{"per sq ft per day kept", map[string]string{"Rate (Rs/SqFt)": "37", "Rent Period": "day", "Rent / Commercials (Display)": "₹37/sqft/day"}, domain.BasisPerSqftDay, 3700, false},
		{"rate disagrees with display = unclear", map[string]string{"Rate (Rs/SqFt)": "20", "Rent / Commercials (Display)": "₹0/sqm/wk"}, "", 0, true},
		{"price with no unit = unclear", map[string]string{"Price (original)": "120"}, "", 0, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := planFor(t, c.cells)
			if c.empty {
				if p.Rent != nil {
					t.Fatalf("want no rent, got %+v", p.Rent)
				}
				return
			}
			if p.Rent == nil || p.Rent.Basis != c.basis || p.Rent.Amount != c.paise || p.Rent.Currency != "INR" {
				t.Fatalf("got %+v", p.Rent)
			}
		})
	}
	if p := planFor(t, map[string]string{"Price (original)": "120"}); p.RentUnclear == "" || !strings.Contains(strings.Join(p.Notes, "\n"), "Rent (unclear") {
		t.Fatalf("unclear rent must be a staff note: %+v", p.Notes)
	}
}

func TestNamesAndHidden(t *testing.T) {
	p := planFor(t, map[string]string{"Organisation / Name": "R Saravanan", "Source Name": "Saravanan", "City": "Chennai", "Cluster": "Thiruvallur"})
	if p.Name != "Warehouse in Thiruvallur" {
		t.Fatalf("person's name must be replaced, got %q", p.Name)
	}
	p = planFor(t, map[string]string{"Organisation / Name": "NA", "State": "Karnataka"})
	if p.Name != "Warehouse in Karnataka" {
		t.Fatalf("got %q", p.Name)
	}
	p = planFor(t, map[string]string{"Organisation / Name": "Jui Warehouse", "Contact Person": "Ramesh"})
	if p.Name != "Jui Warehouse" || p.NameSource != "CSV" {
		t.Fatalf("got %q", p.Name)
	}
	if p := planFor(t, map[string]string{"Organisation / Name": "Hazira CFS(aspirational)"}); !p.Hidden {
		t.Fatal("aspirational row must be hidden")
	}
	if p := planFor(t, map[string]string{"Organisation / Name": "(fake) Global Freight"}); !p.Hidden {
		t.Fatal("fake row must be hidden")
	}
	if p := planFor(t, map[string]string{"Organisation / Name": "Real Co", "Contact Person": "(fake) someone"}); p.Hidden {
		t.Fatal("a marker in a contact column must not hide the row")
	}
}

func TestContactRules(t *testing.T) {
	contactRules.fallbackPhone, contactRules.overrideSource = "+91 00000 00000", "Pan.xlsx"
	contactRules.overridePerson, contactRules.overridePhone = "Staff Person", "1111111111"
	defer func() { contactRules = struct{ fallbackPhone, overrideSource, overridePerson, overridePhone string }{} }()

	p := planFor(t, map[string]string{"Source File": "Pan.xlsx", "Contact Phone": "2222222222"})
	if p.ContactPerson != "Staff Person" || p.ContactPhone != "1111111111" || !p.ContactOverride {
		t.Fatalf("override not applied: %+v", p)
	}
	p = planFor(t, map[string]string{"Source File": "Other.xlsx"})
	if p.ContactPhone != "+91 00000 00000" || !p.PhoneDefaulted {
		t.Fatalf("fallback not applied: %+v", p)
	}
	p = planFor(t, map[string]string{"Source File": "Other.xlsx", "Contact Phone": "3333333333"})
	if p.ContactPhone != "3333333333" || p.PhoneDefaulted {
		t.Fatalf("sheet phone must be kept: %+v", p)
	}
}
