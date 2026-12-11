package main

import (
	"maps"
	"math"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/atharva-ng/crunch/internal/models"
	"github.com/atharva-ng/crunch/internal/warehousehub/domain"
)

// testSnapshot validates the seed tree and industries the way the
// attributes API would, on top of the bootstrapped Warehouse root.
func testSnapshot(t *testing.T) *domain.Snapshot {
	t.Helper()
	root := domain.RootNode()
	root.Fields = append(root.Fields, seedRootFields()...)
	root, err := domain.ValidateNode(domain.NewSnapshot(1, nil, nil), root)
	if err != nil {
		t.Fatalf("seed root fields: %v", err)
	}
	nodes := []models.AttributeNode{root}
	for _, n := range seedTree() {
		v, err := domain.ValidateNode(domain.NewSnapshot(1, nodes, nil), n)
		if err != nil {
			t.Fatalf("seed node %q: %v", n.Key, err)
		}
		nodes = append(nodes, v)
	}
	var inds []models.Industry
	for _, ind := range seedIndustries() {
		v, err := domain.ValidateIndustry(domain.NewSnapshot(1, nodes, inds), ind)
		if err != nil {
			t.Fatalf("seed industry %q: %v", ind.Key, err)
		}
		inds = append(inds, v)
	}
	return domain.NewSnapshot(1, nodes, inds)
}

func testRows(t *testing.T) []row {
	t.Helper()
	f, err := os.Open("testdata/listings.csv")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	rows, err := readRows(f)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestSeedCSVBuilds(t *testing.T) {
	snap := testSnapshot(t)
	rows := testRows(t)
	if len(rows) != 50 {
		t.Fatalf("rows = %d, want 50", len(rows))
	}
	byID := map[string]built{}
	for _, r := range rows {
		b, err := build(snap, r, time.Now().UTC())
		if err != nil {
			t.Fatal(err)
		}
		if !b.Warehouse.Seed || !strings.HasPrefix(b.Warehouse.Name, namePrefix) {
			t.Fatalf("%s: seed markers missing", r.SeedID)
		}
		byID[r.SeedID] = b
	}

	// Spot checks against the planned projection (expected.md).
	p01 := byID["P01"].Warehouse
	for _, c := range []string{"cold_storage", "cold_storage.humidity_control", "blast_freezer", "building.construction:rcc", "insurance.insured"} {
		if !slices.Contains(p01.Chips, c) {
			t.Errorf("P01 chips %v lack %q", p01.Chips, c)
		}
	}
	if !slices.Equal(p01.Fit, []string{"pharma:F", "ecommerce:F", "chemicals:N"}) {
		t.Errorf("P01 fit = %v", p01.Fit)
	}
	if got := byID["P04"].Warehouse; got.TotalSqm != 1000 || got.Price == nil || got.Price.PerSqmMonth != 30000 {
		t.Errorf("P04 area/price = %v / %+v", got.TotalSqm, got.Price)
	}
	if got := byID["P05"].Warehouse.Price; got == nil || !got.Approx || got.PerSqmMonth != 30000 {
		t.Errorf("P05 flat rent price = %+v", got)
	}
	if got := byID["P06"].Warehouse.Price; got == nil || !got.OnRequest {
		t.Errorf("P06 price = %+v, want on request", got)
	}
	if got := byID["P08"].Warehouse.Unk; !slices.Equal(got, []string{"cold_storage.temperature"}) {
		t.Errorf("P08 unk = %v", got)
	}
	if got := byID["K04"].Warehouse.Fit; !slices.Equal(got, []string{"pharma:U", "ecommerce:U", "chemicals:U"}) {
		t.Errorf("K04 fit = %v", got)
	}
	for _, n := range byID["P09"].Warehouse.Nums {
		if n.K == "docks.dock_ratio" && n.V < 2 {
			t.Errorf("P09 dock ratio = %v, want the 2.0 boundary", n.V)
		}
	}
	g06 := byID["G06"]
	if g06.Warehouse.Live != nil || g06.Warehouse.Loc != nil || len(g06.Warehouse.Chips) != 0 ||
		g06.Revision.State != models.RevDraft || !g06.Revision.Open || g06.Rent != nil {
		t.Errorf("G06 should be a bare unpublished draft: %+v", g06.Warehouse.Warehouse)
	}
	if b08 := byID["B08"].Warehouse; b08.Status != models.WarehouseArchived || b08.ArchivedAt == nil || b08.Live == nil {
		t.Errorf("B08 should be archived with a live copy")
	}
	// warehouse.type is projected as a root pick chip on every published
	// listing, split 30 / 13 / 7 by CSV row.
	types := map[string]int{}
	for _, r := range rows {
		w := byID[r.SeedID].Warehouse
		if w.Status == models.WarehouseUnpublished {
			continue
		}
		n := 0
		for _, c := range w.Chips {
			if opt, ok := strings.CutPrefix(c, "warehouse.type:"); ok {
				types[opt]++
				n++
			}
		}
		if n != 1 {
			t.Errorf("%s chips %v: want exactly one warehouse.type chip", r.SeedID, w.Chips)
		}
	}
	if want := map[string]int{"general": 30, "bonded": 13, "ftwz": 6}; !maps.Equal(types, want) {
		t.Errorf("published warehouse.type counts = %v, want %v", types, want)
	}

	// Root bools project as warehouse.<field> chips (true only), the hold
	// capacity as a warehouse.hold_capacity_mt num ≈ sqm ÷ 10. Hazmat
	// listings always hold a fire NOC and are never food grade.
	bools := map[string]int{}
	// Rows whose missing doors / height is the test case itself.
	noDoors := map[string]bool{"P07": true, "K04": true, "S05": true}
	noHeight := map[string]bool{"P07": true, "K04": true, "O06": true, "O09": true}
	for _, r := range rows {
		w := byID[r.SeedID].Warehouse
		if w.Status == models.WarehouseUnpublished {
			continue
		}
		for _, f := range []string{"food_grade", "open_yard", "racked", "transport_available", "fire_noc"} {
			if slices.Contains(w.Chips, "warehouse."+f) {
				bools[f]++
			}
		}
		if slices.Contains(w.Chips, "hazmat") &&
			(!slices.Contains(w.Chips, "warehouse.fire_noc") || slices.Contains(w.Chips, "warehouse.food_grade")) {
			t.Errorf("%s: hazmat listing chips %v, want fire_noc and no food_grade", r.SeedID, w.Chips)
		}
		hold, doors, height := numOf(w.Nums, "warehouse.hold_capacity_mt"), numOf(w.Nums, "docks.dock_doors"), numOf(w.Nums, "building.clear_height")
		if hold == nil || math.Abs(*hold-math.Round(w.TotalSqm/10)) > 1 {
			t.Errorf("%s: hold_capacity_mt = %v, want ≈ %v", r.SeedID, hold, math.Round(w.TotalSqm/10))
		}
		if (doors == nil) != noDoors[r.SeedID] || (height == nil) != noHeight[r.SeedID] {
			t.Errorf("%s: dock_doors %v / clear_height %v: every listing but the missing-value test rows needs both", r.SeedID, doors, height)
		}
	}
	if want := map[string]int{"food_grade": 15, "open_yard": 13, "racked": 22, "transport_available": 26, "fire_noc": 31}; !maps.Equal(bools, want) {
		t.Errorf("published root bool chip counts = %v, want %v", bools, want)
	}

	for _, id := range []string{"P05", "K05", "O06"} {
		if byID[id].Warehouse.Live.Attributes.Value(domain.RootKey, "description") != nil {
			t.Errorf("%s should have no description", id)
		}
	}
}

// numOf returns the value of nums key k (nil when absent).
func numOf(nums []models.NumFact, k string) *float64 {
	for _, n := range nums {
		if n.K == k {
			return &n.V
		}
	}
	return nil
}

func TestReadRowsRejectsNonSeed(t *testing.T) {
	const header = "seed,seed_id,name,status,city,locality,postal_code,country,lat,lng,area_value,area_unit,rent_inr,rent_basis,rent_on_request,description\n"
	for name, line := range map[string]string{
		"seed false":   "false,X1,TEST-X1,live,Pune,Chakan,410501,IN,18.7,73.8,1000,sqm,100,per_sqm_month,false,\n",
		"no prefix":    "true,X1,Real Warehouse,live,Pune,Chakan,410501,IN,18.7,73.8,1000,sqm,100,per_sqm_month,false,\n",
		"bad status":   "true,X1,TEST-X1,draft,Pune,Chakan,410501,IN,18.7,73.8,1000,sqm,100,per_sqm_month,false,\n",
		"bad number":   "true,X1,TEST-X1,live,Pune,Chakan,410501,IN,north,73.8,1000,sqm,100,per_sqm_month,false,\n",
		"duplicate id": "true,X1,TEST-X1,live,Pune,Chakan,410501,IN,18.7,73.8,1000,sqm,100,per_sqm_month,false,\ntrue,X1,TEST-X1,live,Pune,Chakan,410501,IN,18.7,73.8,1000,sqm,100,per_sqm_month,false,\n",
	} {
		if _, err := readRows(strings.NewReader(header + line)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
