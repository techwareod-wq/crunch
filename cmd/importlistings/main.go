// Command importlistings replaces the marketplace's listings with the rows
// of a listings CSV (the 2026-12-28 "final website upload" sheet).
//
// Default is a dry run: it reads the CSV and the target database (read-only),
// decides every row, checks the photos, and writes a report and a plan hash.
// Nothing is written to the database or to storage.
//
//	go run ./cmd/importlistings --csv FILE --out DIR                    # dry run
//	go run ./cmd/importlistings --csv FILE --out DIR --apply --plan-hash H
//	go run ./cmd/importlistings --out DIR --undo BATCH
//
// --apply (only with the plan hash the dry run printed, so exactly the
// reviewed plan is applied) uploads the photos, then in ONE transaction adds
// the staff-only root fields, archives every live listing (never deletes),
// inserts all rows (hidden rows unpublished) and verifies the counts; any
// failure rolls everything back. --undo reverses one batch in one
// transaction.
//
// MONGO_URI / MONGO_DB_NAME come from .env (the environment wins) and are
// never printed. The shared crunchDB needs --allow-shared-db
// --confirm-db=crunchDB --allow-remote-host and a fingerprint
// (--expect-id/--expect-name) proving it is the intended cluster.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/joho/godotenv"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"go.mongodb.org/mongo-driver/mongo/readpref"

	"github.com/atharva-ng/crunch/internal/models"
)

const actor = "csv-import"

type opts struct {
	csv, out, envFile        string
	apply                    bool
	planHash, undo           string
	expectID, expectName     string
	allowShared, allowRemote bool
	confirmDB                string
	skipPhotos               bool
	importWithoutPhotos      bool
}

func main() {
	var o opts
	flag.StringVar(&o.csv, "csv", "", "listings CSV")
	flag.StringVar(&o.out, "out", "", "directory for the report and batch files")
	flag.StringVar(&o.envFile, "env-file", ".env", "env file (variables already set win)")
	flag.BoolVar(&o.apply, "apply", false, "write: upload photos, then archive + insert in one transaction")
	flag.StringVar(&o.planHash, "plan-hash", "", "the plan hash the dry run printed (required with --apply)")
	flag.StringVar(&o.undo, "undo", "", "undo this import batch")
	flag.StringVar(&o.expectID, "expect-id", "", "a warehouses _id (hex) that must exist in the target")
	flag.StringVar(&o.expectName, "expect-name", "", "the name that warehouse must have")
	flag.BoolVar(&o.allowShared, "allow-shared-db", false, "allow the shared crunchDB (needs --confirm-db, --allow-remote-host, --expect-id)")
	flag.BoolVar(&o.allowRemote, "allow-remote-host", false, "allow a MongoDB that isn't this machine")
	flag.StringVar(&o.confirmDB, "confirm-db", "", "must equal MONGO_DB_NAME exactly with --allow-shared-db")
	flag.BoolVar(&o.skipPhotos, "skip-photos", false, "don't download or copy photos")
	flag.BoolVar(&o.importWithoutPhotos, "import-without-photos", false, "with --skip-photos on the shared database: the owner chose to import without copying photos (links stay in staff notes)")
	flag.StringVar(&contactRules.fallbackPhone, "fallback-phone", "", "contact phone for rows with a blank Contact Phone (required)")
	flag.StringVar(&contactRules.overrideSource, "contact-override-source", "", "Source File whose rows get the override contact")
	flag.StringVar(&contactRules.overridePerson, "contact-override-person", "", "contact person for those rows")
	flag.StringVar(&contactRules.overridePhone, "contact-override-phone", "", "contact phone for those rows")
	flag.Float64Var(&heightMinFt, "height-min-ft", 0, "set the height field's minimum to this many feet (0 = leave the rule alone)")
	flag.Parse()
	if o.undo == "" && contactRules.fallbackPhone == "" {
		fail("--fallback-phone is required")
	}
	if cr := contactRules; cr.overrideSource != "" && (cr.overridePerson == "" || cr.overridePhone == "") {
		fail("--contact-override-source needs --contact-override-person and --contact-override-phone")
	}
	if o.out == "" {
		fail("--out is required")
	}
	if err := godotenv.Load(o.envFile); err != nil && !os.IsNotExist(err) {
		fail("load env file: %v", err)
	}
	uri, dbName := os.Getenv("MONGO_URI"), os.Getenv("MONGO_DB_NAME")
	t, err := checkTarget(uri, dbName, os.Getenv("ENVIRONMENT"), guardOpts{AllowRemote: o.allowRemote, AllowShared: o.allowShared, ConfirmDB: o.confirmDB})
	if err != nil {
		fail("%v", err)
	}
	if t.shared && o.expectID == "" {
		fail("the shared database needs --expect-id (and --expect-name) to prove it is the intended cluster")
	}
	if o.apply && o.planHash == "" {
		fail("--apply needs --plan-hash from the dry run")
	}
	if o.apply && o.skipPhotos && t.shared && !o.importWithoutPhotos {
		fail("--skip-photos on the shared database also needs --import-without-photos (the owner's decision)")
	}
	if err := os.MkdirAll(o.out, 0o700); err != nil {
		fail("%v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	client, err := mongo.Connect(ctx, options.Client().ApplyURI(uri))
	if err != nil {
		fail("connect: %s", redact(err, uri))
	}
	defer client.Disconnect(context.Background())
	if err := client.Ping(ctx, readpref.Primary()); err != nil {
		fail("ping: %s", redact(err, uri))
	}
	models.DB = client.Database(t.dbName)
	host := map[bool]string{true: "local", false: "remote"}[t.local]
	fmt.Printf("target: db=%s host=%s\n", t.dbName, host)
	if o.expectID != "" {
		fp, err := fingerprint(ctx, o.expectID, o.expectName)
		if err != nil {
			fail("%s", redact(err, uri))
		}
		fmt.Println("fingerprint OK:", fp)
	}

	if o.undo != "" {
		if err := undo(ctx, client, o.undo, o.out); err != nil {
			fail("undo: %s", redact(err, uri))
		}
		return
	}
	if o.csv == "" {
		fail("--csv is required")
	}
	csvBytes, err := os.ReadFile(o.csv)
	if err != nil {
		fail("read csv: %v", err)
	}
	head, rows, err := readCSV(bytesReader(csvBytes))
	if err != nil {
		fail("csv: %v", err)
	}
	plan, err := makePlan(head, rows)
	if err != nil {
		fail("csv: %v", err)
	}
	st, err := readState(ctx)
	if err != nil {
		fail("%s", redact(err, uri))
	}
	fitTree(st.Snap, plan)
	csvSum := sha256.Sum256(csvBytes)
	hash := planHash(plan, hex.EncodeToString(csvSum[:]), st)

	var photos map[int]*photo
	var photoErrs map[int]string
	if !o.skipPhotos {
		photos, photoErrs = fetchPhotos(ctx, plan)
	}
	media := mediaTargetFromEnv()

	// Every row must build (validate) before anything is written.
	builtRows, buildErrs := buildAll(st, plan, "dry-run", photos, time.Now().UTC())
	rep := writeReport(o.out, t.dbName, host, st, plan, builtRows, buildErrs, photos, photoErrs, media, o.skipPhotos, hash)
	if !o.apply {
		fmt.Printf("\nDRY RUN: nothing was written. Report: %s\nplan hash: %s\n", rep, hash)
		if len(buildErrs) > 0 {
			os.Exit(1)
		}
		return
	}

	if hash != o.planHash {
		fail("the plan changed since the dry run (CSV, live listings or attribute tree): hash %s, expected %s. Run the dry run again and review it.", hash, o.planHash)
	}
	if len(buildErrs) > 0 || len(photoErrs) > 0 {
		fail("%d row(s) don't build and %d photo(s) failed: nothing written", len(buildErrs), len(photoErrs))
	}
	batch := time.Now().UTC().Format("20060102-150405") + "-" + primitive.NewObjectID().Hex()[18:]
	now := time.Now().UTC()
	builtRows, buildErrs = buildAll(st, plan, batch, photos, now)
	if len(buildErrs) > 0 {
		fail("rows failed to build: %v", buildErrs)
	}
	var uploaded []string
	if !o.skipPhotos {
		if uploaded, err = uploadPhotos(ctx, media, builtRows, photos); err != nil {
			fail("photos: %v (nothing written to the database)", err)
		}
		fmt.Printf("photos: %d copied to website storage and checked through %s\n", len(uploaded), media.BaseURL)
	}
	res, err := apply(ctx, client, st, builtRows, batch, hash, now, uploaded)
	if err != nil {
		if len(uploaded) > 0 {
			deletePhotos(context.Background(), media, uploaded)
		}
		fail("ROLLED BACK, nothing changed: %s", redact(err, uri))
	}
	b, _ := json.MarshalIndent(res, "", "  ")
	_ = os.WriteFile(filepath.Join(o.out, "batch-"+batch+".json"), b, 0o600)
	fmt.Printf("\nAPPLIED batch %s\n  archived (were live): %d\n  inserted live: %d\n  inserted hidden (unpublished): %d\n  root fields added: %v\n  photos: %d\nundo: go run ./cmd/importlistings --out %s --undo %s [same target flags]\n",
		batch, len(res.ArchivedIDs), res.Live, res.Hidden, res.AddedFields, len(uploaded), o.out, batch)
}

func fingerprint(ctx context.Context, id, name string) (string, error) {
	oid, err := primitive.ObjectIDFromHex(id)
	if err != nil {
		return "", fmt.Errorf("--expect-id: %w", err)
	}
	var w struct {
		Name   string `bson:"name"`
		Status string `bson:"status"`
	}
	if err := models.Collection("warehouses").FindOne(ctx, bson.M{"_id": oid}).Decode(&w); err != nil {
		return "", fmt.Errorf("fingerprint: warehouse %s not found (%v): wrong database, stopped", id, err)
	}
	if name != "" && w.Name != name {
		return "", fmt.Errorf("fingerprint: warehouse %s is named %q, expected %q: wrong database, stopped", id, w.Name, name)
	}
	return fmt.Sprintf("warehouses %s = %q (%s)", id, w.Name, w.Status), nil
}

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "importlistings: "+format+"\n", args...)
	os.Exit(1)
}
