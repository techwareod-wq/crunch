package main

// Integration tests against a real MongoDB: seed a CSV into a fresh
// throwaway database and run its expected queries (testdata/expected_*.json)
// through the real search service via verify(), then check --delete-seed
// removes only seed docs. Skipped unless WH_MONGO_TEST_URI is set (same
// convention as searchService):
//
//	WH_MONGO_TEST_URI=mongodb://127.0.0.1:27017 go test ./cmd/seedwarehouses -run Integration

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/atharva-ng/crunch/internal/config"
	"github.com/atharva-ng/crunch/internal/models"
	"github.com/atharva-ng/crunch/internal/warehousehub/domain"
)

func testValues() config.WarehouseHubValues {
	return config.WarehouseHubValues{Search: config.SearchValues{
		DefaultRadiusKm: map[string]int{"IN": 25, "default": 25}, RadiusSteps: []int{25, 50, 100, 250},
		MinResults: 3, PageLimitDefault: 20, PageLimitMax: 50, Currency: map[string]string{"IN": "INR"},
	}}
}

// freshDB connects models to a new database with the service's indexes and
// the bootstrapped Warehouse root, dropped after the test.
func freshDB(t *testing.T) context.Context {
	t.Helper()
	uri := os.Getenv("WH_MONGO_TEST_URI")
	if uri == "" {
		t.Skip("WH_MONGO_TEST_URI not set")
	}
	ctx := context.Background()
	if err := models.Connect(uri, fmt.Sprintf("wh_seed_it_%d", time.Now().UnixNano())); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = models.DB.Drop(context.Background()) })
	for _, ensure := range []func(context.Context) error{models.EnsureWarehouseIndexes, models.EnsureWarehouseSearchIndexes,
		models.EnsureAttributeNodeIndexes, models.EnsureIndustryIndexes} {
		if err := ensure(ctx); err != nil {
			t.Fatal(err)
		}
	}
	return ctx
}

func seedCSV(t *testing.T, ctx context.Context, snap *domain.Snapshot, path string) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	rows, err := readRows(f)
	if err != nil {
		t.Fatal(err)
	}
	var docs []built
	for _, r := range rows {
		b, err := build(snap, r, time.Now().UTC())
		if err != nil {
			t.Fatal(err)
		}
		docs = append(docs, b)
	}
	if err := insertBuilt(ctx, docs); err != nil {
		t.Fatal(err)
	}
}

func checkExpected(t *testing.T, ctx context.Context, snap *domain.Snapshot, path string) {
	t.Helper()
	exp, err := loadExpected(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range verify(ctx, snap, testValues(), exp) {
		if r.Mismatch {
			t.Errorf("%s (%s): err=%v\n got  %v\n want %v", r.Query.ID, r.Query.Label, r.Err, r.Got, r.Query.Want)
		}
	}
}

func TestIntegrationLocalTree(t *testing.T) {
	ctx := freshDB(t)
	root := domain.RootNode()
	root.Version = 1
	if err := models.InsertAttributeNode(ctx, &root); err != nil {
		t.Fatal(err)
	}
	snap, added, err := ensureTree(ctx, false)
	if err != nil || added != len(seedRootFields())+len(seedTree())+len(seedIndustries()) {
		t.Fatalf("ensureTree: added %d, err %v", added, err)
	}
	if _, again, err := ensureTree(ctx, false); err != nil || again != 0 {
		t.Fatalf("ensureTree is not idempotent: added %d, err %v", again, err)
	}
	seedCSV(t, ctx, snap, "testdata/listings.csv")
	checkExpected(t, ctx, snap, "testdata/expected_local.json")

	// --delete-seed: a doc missing either marker must survive.
	if _, err := models.Collection(collWarehouses).InsertMany(ctx, []any{
		bson.M{"name": "TEST-not-seeded", "status": "live", "short_id": "keep0001"},
		bson.M{"name": "Real warehouse", "seed": true, "status": "live", "short_id": "keep0002"},
	}); err != nil {
		t.Fatal(err)
	}
	dry, err := deleteSeed(ctx, true, true)
	if err != nil || dry.Warehouses != 50 || dry.Revisions != 50 || dry.Rents != 49 || dry.Nodes != 7 || dry.Industries != 3 {
		t.Fatalf("dry run: %+v, %v", dry, err)
	}
	if n, _ := countSeed(ctx); n != 50 {
		t.Fatalf("dry run wrote: %d seed docs left", n)
	}
	rep, err := deleteSeed(ctx, false, true)
	if err != nil || rep.Warehouses != 50 || rep.Revisions != 50 || rep.Rents != 49 || rep.Nodes != 7 || rep.Industries != 3 {
		t.Fatalf("delete: %+v, %v", rep, err)
	}
	if left, _ := models.Collection(collWarehouses).CountDocuments(ctx, bson.M{}); left != 2 {
		t.Fatalf("%d warehouses left, want the 2 non-seed docs", left)
	}
	if nodes, _ := models.ListAttributeNodes(ctx); len(nodes) != 1 || nodes[0].Key != domain.RootKey {
		t.Fatalf("attribute nodes left: %d (want only the root)", len(nodes))
	}
}

// TestIntegrationSharedTree seeds listings_shared.csv against a copy of the
// shared crunchDB tree (testdata/shared_tree.json), with real-looking
// non-seed listings alongside, and checks expected_shared.json.
func TestIntegrationSharedTree(t *testing.T) {
	ctx := freshDB(t)
	var tree struct {
		Nodes      []models.AttributeNode `json:"nodes"`
		Industries []models.Industry      `json:"industries"`
	}
	b, err := os.ReadFile("testdata/shared_tree.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &tree); err != nil {
		t.Fatal(err)
	}
	for i := range tree.Nodes {
		if err := models.InsertAttributeNode(ctx, &tree.Nodes[i]); err != nil {
			t.Fatal(err)
		}
	}
	for i := range tree.Industries {
		if err := models.InsertIndustry(ctx, &tree.Industries[i]); err != nil {
			t.Fatal(err)
		}
	}
	snap, err := loadSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Stand-ins for the shared DB's real listings: they match broad queries
	// but must never count as seed results.
	if _, err := models.Collection(collWarehouses).InsertMany(ctx, []any{
		bson.M{"name": "Ware. 1", "status": "live", "short_id": "real0001", "country": "IN", "total_sqm": 929.03,
			"chips": bson.A{"coldstorage", "dangerous_goods"}, "unk": bson.A{}, "nums": bson.A{}, "fit": bson.A{"dangerous_goods:F"},
			"loc": bson.M{"type": "Point", "coordinates": bson.A{72.87, 19.07}}},
		bson.M{"name": "ware 2", "status": "live", "short_id": "real0002", "country": "IN", "total_sqm": 1393.5,
			"chips": bson.A{"heavymachinery"}, "unk": bson.A{}, "nums": bson.A{}, "fit": bson.A{"dangerous_goods:N"}},
	}); err != nil {
		t.Fatal(err)
	}
	seedCSV(t, ctx, snap, "testdata/listings_shared.csv")
	checkExpected(t, ctx, snap, "testdata/expected_shared.json")

	// Without the bundled tree, the delete leaves the database's own nodes.
	rep, err := deleteSeed(ctx, false, false)
	if err != nil || rep.Warehouses != 50 {
		t.Fatalf("delete: %+v, %v", rep, err)
	}
	if left, _ := models.Collection(collWarehouses).CountDocuments(ctx, bson.M{}); left != 2 {
		t.Fatalf("%d warehouses left, want the 2 real ones", left)
	}
	if nodes, _ := models.ListAttributeNodes(ctx); len(nodes) != len(tree.Nodes) {
		t.Fatalf("attribute nodes left: %d, want %d", len(nodes), len(tree.Nodes))
	}
}
