// Command seedwarehouses loads the TEST- warehouse listings in a CSV straight
// into MongoDB, as live/archived/unpublished docs with the same search
// projection approve would write, so every search filter can be tested
// against known data. --delete-seed removes them again.
//
// MONGO_URI and MONGO_DB_NAME come from .env (or the environment, which wins
// over .env). The URI is never printed: after connecting it prints only the
// database name, local/remote, the collection, its document count and how
// many TEST- docs exist. It refuses to run unless the database is clearly
// disposable (name contains test/seed/local/dev, never "prod") and on this
// machine (--allow-remote-host overrides only the host check).
//
//	go run ./cmd/seedwarehouses --with-tree --dry-run   # plan, no writes
//	go run ./cmd/seedwarehouses --with-tree             # tree + 50 listings
//	go run ./cmd/seedwarehouses --delete-seed --with-tree
//	go run ./cmd/seedwarehouses --verify cmd/seedwarehouses/testdata/expected_local.json
//
// The CSV names attributes by the target tree's keys (see rows.go), so the
// same tool seeds any tree: testdata/listings.csv targets the bundled test
// tree (--with-tree), testdata/listings_shared.csv the shared crunchDB tree
// (no --with-tree: it uses the database's own nodes).
//
// The shared crunchDB needs all three of --allow-shared-db,
// --confirm-db=crunchDB (exact match) and --allow-remote-host; "prod" names
// and ENVIRONMENT=production stay refused regardless.
//
// --with-tree adds the test attribute tree and industries the CSV is written
// against (only keys that are missing; a key the seed didn't create is a
// conflict). The running service picks rule changes up on its snapshot
// refresh; restart it to see them at once.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/joho/godotenv"

	"github.com/atharva-ng/crunch/internal/config"
	"github.com/atharva-ng/crunch/internal/models"
	"github.com/atharva-ng/crunch/internal/warehousehub/domain"
)

const defaultCSV = "cmd/seedwarehouses/testdata/listings.csv"

func main() {
	csvPath := flag.String("csv", defaultCSV, "seed CSV")
	envFile := flag.String("env-file", ".env", "env file to load (variables already set in the environment win)")
	dryRun := flag.Bool("dry-run", false, "show what would change, write nothing")
	del := flag.Bool("delete-seed", false, "remove the seed listings (seed: true and a TEST- name) instead of inserting")
	withTree := flag.Bool("with-tree", false, "also add (or with --delete-seed remove) the seed attribute tree and industries")
	allowRemote := flag.Bool("allow-remote-host", false, "allow a MongoDB host that isn't this machine (name guards still apply)")
	allowShared := flag.Bool("allow-shared-db", false, "allow the shared database (crunchDB); also needs --confirm-db and --allow-remote-host")
	confirmDB := flag.String("confirm-db", "", "must equal MONGO_DB_NAME exactly when --allow-shared-db is used")
	showTree := flag.Bool("show-tree", false, "print the target's attribute tree and industries as JSON (read-only) and exit")
	verifyPath := flag.String("verify", "", "run the expected queries in this JSON (testdata/expected_*.json) through search on the target and compare the TEST- listings (read-only)")
	flag.Parse()

	if err := godotenv.Load(*envFile); err != nil && !os.IsNotExist(err) {
		fail("load %s: %v", *envFile, err)
	}
	uri, dbName := os.Getenv("MONGO_URI"), os.Getenv("MONGO_DB_NAME")
	t, err := checkTarget(uri, dbName, os.Getenv("ENVIRONMENT"),
		guardOpts{AllowRemote: *allowRemote, AllowShared: *allowShared, ConfirmDB: *confirmDB})
	if err != nil {
		fail("%v", err)
	}
	host := "local"
	if !t.local {
		host = "remote"
	}

	// Parse before connecting: a bad CSV never reaches the database.
	var rows []row
	if !*del && !*showTree && *verifyPath == "" {
		f, err := os.Open(*csvPath)
		if err != nil {
			fail("open csv: %v", err)
		}
		rows, err = readRows(f)
		f.Close()
		if err != nil {
			fail("csv: %v", err)
		}
	}

	if err := models.Connect(uri, t.dbName); err != nil {
		fail("connect to mongo: %s", redact(err, uri))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	// The only target details ever printed: no URI, no host names.
	total, testDocs, err := targetCounts(ctx)
	if err != nil {
		fail("%s", redact(err, uri))
	}
	fmt.Printf("db=%s host=%s collection=%s documents=%d test_docs=%d\n", t.dbName, host, collWarehouses, total, testDocs)

	if *showTree {
		snap, err := loadSnapshot(ctx)
		if err != nil {
			fail("%s", redact(err, uri))
		}
		out, err := json.MarshalIndent(map[string]any{"rulesVersion": snap.Version, "nodes": snap.Nodes, "industries": snap.Industries}, "", "  ")
		if err != nil {
			fail("%v", err)
		}
		fmt.Println(string(out))
		return
	}

	if *verifyPath != "" {
		exp, err := loadExpected(*verifyPath)
		if err != nil {
			fail("%v", err)
		}
		snap, err := loadSnapshot(ctx)
		if err != nil {
			fail("%s", redact(err, uri))
		}
		var cfg config.AppConfig
		cfg.LoadEnvConfig()
		if err := config.LoadValues(&cfg); err != nil {
			fail("load values: %v", err)
		}
		if printVerify(verify(ctx, snap, cfg.Values.WarehouseHub, exp)) > 0 {
			os.Exit(1)
		}
		return
	}

	if *del {
		rep, err := deleteSeed(ctx, *dryRun, *withTree)
		verb := "deleted"
		if *dryRun {
			verb = "would delete"
		}
		fmt.Printf("%s: %d warehouses, %d revisions, %d rents, %d media docs, %d attribute nodes, %d industries\n",
			verb, rep.Warehouses, rep.Revisions, rep.Rents, rep.Media, rep.Nodes, rep.Industries)
		if err != nil {
			fail("%s", redact(err, uri))
		}
		return
	}

	if n, err := countSeed(ctx); err != nil {
		fail("%s", redact(err, uri))
	} else if n > 0 {
		fail("%d seed listings already exist: run with --delete-seed first", n)
	}
	// Without --with-tree the CSV is built against the target's own tree;
	// a column it doesn't know fails in build() before anything is written.
	var snap *domain.Snapshot
	if *withTree {
		var added int
		if snap, added, err = ensureTree(ctx, *dryRun); err != nil {
			fail("%s", redact(err, uri))
		}
		if added > 0 {
			fmt.Printf("attribute tree: %d root fields/nodes/industries %s (rulesVersion %d)\n", added, map[bool]string{true: "would be added", false: "added"}[*dryRun], snap.Version)
		} else {
			fmt.Printf("attribute tree: seed tree already in place (rulesVersion %d)\n", snap.Version)
		}
	} else {
		if snap, err = loadSnapshot(ctx); err != nil {
			fail("%s", redact(err, uri))
		}
		fmt.Printf("attribute tree: using the database's own tree (rulesVersion %d)\n", snap.Version)
	}

	now := time.Now().UTC()
	docs := make([]built, 0, len(rows))
	byStatus := map[string]int{}
	for _, r := range rows {
		b, err := build(snap, r, now)
		if err != nil {
			fail("%v", err)
		}
		docs = append(docs, b)
		byStatus[r.Status]++
	}
	if *dryRun {
		for _, b := range docs {
			w := b.Warehouse
			fmt.Printf("  %-4s %-11s chips=%-2d unk=%-2d fit=%s\n", w.SeedID, w.Status, len(w.Chips), len(w.Unk), strings.Join(w.Fit, ","))
		}
	} else if err := insertBuilt(ctx, docs); err != nil {
		fail("%s", redact(err, uri))
	}
	keys := make([]string, 0, len(byStatus))
	for k := range byStatus {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := []string{}
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%d", k, byStatus[k]))
	}
	verb := "inserted"
	if *dryRun {
		verb = "would insert"
	}
	fmt.Printf("%s %d listings (%s)\n", verb, len(docs), strings.Join(parts, " "))
}

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "seedwarehouses: "+format+"\n", args...)
	os.Exit(1)
}
