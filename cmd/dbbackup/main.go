// Command dbbackup makes a read-only copy of a whole MongoDB database and
// proves that the copy restores.
//
//	go run ./cmd/dbbackup export  --out DIR [--expect-id HEX --expect-name NAME]
//	go run ./cmd/dbbackup verify  --dir DIR --restore-uri mongodb://127.0.0.1:27017 --restore-db NAME
//
// export reads MONGO_URI / MONGO_DB_NAME from .env (the environment wins) and
// only ever runs find, listCollections and listIndexes: it writes nothing to
// the source. It writes the mongodump layout (<coll>.bson + <coll>.metadata.json)
// plus manifest.json with each collection's document count and the SHA-256 of
// its documents in _id order, so the files also restore with mongorestore.
// --expect-id/--expect-name make it refuse a database that does not hold that
// warehouse (a fingerprint of the intended cluster) before anything is read.
//
// verify restores the files into an empty database on this machine (the URI
// must be localhost and the name must contain "restore") and checks every
// collection's count, hash and index names against the manifest.
//
// The URI, host names and credentials are never printed.
package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/joho/godotenv"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"go.mongodb.org/mongo-driver/mongo/readconcern"
	"go.mongodb.org/mongo-driver/mongo/readpref"
)

type collManifest struct {
	Name    string   `json:"name"`
	Count   int64    `json:"count"`
	SHA256  string   `json:"sha256"`
	Indexes []string `json:"indexes"`
}

type manifest struct {
	DB          string         `json:"db"`
	StartedAt   time.Time      `json:"started_at"`
	FinishedAt  time.Time      `json:"finished_at"`
	ReadMode    string         `json:"read_mode"`
	Fingerprint string         `json:"fingerprint,omitempty"`
	Collections []collManifest `json:"collections"`
	Skipped     []string       `json:"skipped,omitempty"`
}

func main() {
	if len(os.Args) < 2 {
		fail("usage: dbbackup export|verify [flags]")
	}
	switch os.Args[1] {
	case "export":
		runExport(os.Args[2:])
	case "verify":
		runVerify(os.Args[2:])
	default:
		fail("unknown command %q", os.Args[1])
	}
}

func runExport(args []string) {
	fs := flag.NewFlagSet("export", flag.ExitOnError)
	out := fs.String("out", "", "new, empty directory to write the backup to")
	envFile := fs.String("env-file", ".env", "env file (variables already set win)")
	expectID := fs.String("expect-id", "", "a warehouses _id (hex) that must exist in the source")
	expectName := fs.String("expect-name", "", "the name that warehouse must have")
	_ = fs.Parse(args)
	if *out == "" {
		fail("--out is required")
	}
	if err := godotenv.Load(*envFile); err != nil && !os.IsNotExist(err) {
		fail("load env file: %v", err)
	}
	uri, dbName := os.Getenv("MONGO_URI"), strings.TrimSpace(os.Getenv("MONGO_DB_NAME"))
	if uri == "" || dbName == "" {
		fail("MONGO_URI and MONGO_DB_NAME must be set")
	}
	if entries, err := os.ReadDir(*out); err == nil && len(entries) > 0 {
		fail("%s is not empty", *out)
	}
	if err := os.MkdirAll(*out, 0o700); err != nil {
		fail("%v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	client, err := mongo.Connect(ctx, options.Client().ApplyURI(uri).SetReadPreference(readpref.Primary()).SetReadConcern(readconcern.Majority()))
	if err != nil {
		fail("connect: %s", redact(err, uri))
	}
	defer client.Disconnect(context.Background())
	if err := client.Ping(ctx, readpref.Primary()); err != nil {
		fail("ping: %s", redact(err, uri))
	}
	db := client.Database(dbName)

	m := manifest{DB: dbName, StartedAt: time.Now().UTC()}
	if *expectID != "" {
		oid, err := primitive.ObjectIDFromHex(*expectID)
		if err != nil {
			fail("--expect-id: %v", err)
		}
		var w struct {
			Name   string `bson:"name"`
			Status string `bson:"status"`
		}
		if err := db.Collection("warehouses").FindOne(ctx, bson.M{"_id": oid}).Decode(&w); err != nil {
			fail("fingerprint: warehouse %s not found in %s (%s): wrong database, nothing exported", *expectID, dbName, redact(err, uri))
		}
		if *expectName != "" && w.Name != *expectName {
			fail("fingerprint: warehouse %s is named %q, expected %q: wrong database, nothing exported", *expectID, w.Name, *expectName)
		}
		m.Fingerprint = fmt.Sprintf("warehouses %s = %q (%s)", *expectID, w.Name, w.Status)
		fmt.Println("fingerprint OK:", m.Fingerprint)
	}

	// One consistent point in time when the server allows snapshot reads;
	// otherwise majority reads, collection by collection.
	readCtx := ctx
	m.ReadMode = "majority (per collection)"
	if sess, err := client.StartSession(options.Session().SetSnapshot(true)); err == nil {
		sctx := mongo.NewSessionContext(ctx, sess)
		if err := db.Collection("warehouses").FindOne(sctx, bson.M{}).Err(); err == nil || errors.Is(err, mongo.ErrNoDocuments) {
			readCtx, m.ReadMode = sctx, "snapshot"
			defer sess.EndSession(context.Background())
		} else {
			sess.EndSession(context.Background())
		}
	}
	fmt.Println("read mode:", m.ReadMode)

	specs, err := db.ListCollectionSpecifications(ctx, bson.M{})
	if err != nil {
		fail("list collections: %s", redact(err, uri))
	}
	sort.Slice(specs, func(i, j int) bool { return specs[i].Name < specs[j].Name })
	for _, s := range specs {
		if s.Type != "collection" || strings.HasPrefix(s.Name, "system.") {
			m.Skipped = append(m.Skipped, s.Name+" ("+s.Type+")")
			continue
		}
		cm, err := exportCollection(readCtx, ctx, db, s, *out)
		if err != nil {
			fail("%s: %s", s.Name, redact(err, uri))
		}
		fmt.Printf("  %-28s %7d docs  %d indexes\n", cm.Name, cm.Count, len(cm.Indexes))
		m.Collections = append(m.Collections, cm)
	}
	m.FinishedAt = time.Now().UTC()
	b, _ := json.MarshalIndent(m, "", "  ")
	if err := os.WriteFile(filepath.Join(*out, "manifest.json"), b, 0o600); err != nil {
		fail("%v", err)
	}
	fmt.Printf("exported %d collections of %s to %s\n", len(m.Collections), dbName, *out)
}

func exportCollection(readCtx, ctx context.Context, db *mongo.Database, s *mongo.CollectionSpecification, dir string) (collManifest, error) {
	cm := collManifest{Name: s.Name, Indexes: []string{}}
	f, err := os.OpenFile(filepath.Join(dir, s.Name+".bson"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return cm, err
	}
	defer f.Close()
	w := bufio.NewWriter(f)
	h := sha256.New()
	cur, err := db.Collection(s.Name).Find(readCtx, bson.M{}, options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}))
	if err != nil {
		return cm, err
	}
	for cur.Next(readCtx) {
		if _, err := w.Write(cur.Current); err != nil {
			return cm, err
		}
		h.Write(cur.Current)
		cm.Count++
	}
	if err := cur.Err(); err != nil {
		return cm, err
	}
	cur.Close(ctx)
	if err := w.Flush(); err != nil {
		return cm, err
	}
	cm.SHA256 = hex.EncodeToString(h.Sum(nil))

	ic, err := db.Collection(s.Name).Indexes().List(ctx)
	if err != nil {
		return cm, err
	}
	var idx []bson.D // ordered: compound index keys must keep their order
	if err := ic.All(ctx, &idx); err != nil {
		return cm, err
	}
	if cm.Indexes, err = indexSigs(idx); err != nil {
		return cm, err
	}
	opts := bson.D{}
	if s.Options != nil {
		_ = bson.Unmarshal(s.Options, &opts)
	}
	meta := bson.D{{Key: "indexes", Value: idx}, {Key: "options", Value: opts}, {Key: "collectionName", Value: s.Name}, {Key: "type", Value: "collection"}}
	mb, err := bson.MarshalExtJSON(meta, true, false)
	if err != nil {
		return cm, err
	}
	return cm, os.WriteFile(filepath.Join(dir, s.Name+".metadata.json"), mb, 0o600)
}

func runVerify(args []string) {
	fs := flag.NewFlagSet("verify", flag.ExitOnError)
	dir := fs.String("dir", "", "backup directory written by export")
	ruri := fs.String("restore-uri", "mongodb://127.0.0.1:27017", "local MongoDB to restore into")
	rdb := fs.String("restore-db", "", "empty database name to restore into (must contain \"restore\")")
	_ = fs.Parse(args)
	if *dir == "" || *rdb == "" {
		fail("--dir and --restore-db are required")
	}
	if !strings.Contains(strings.ToLower(*rdb), "restore") {
		fail("--restore-db must contain \"restore\"")
	}
	u, err := url.Parse(*ruri)
	if err != nil || u.Scheme != "mongodb" || (u.Hostname() != "127.0.0.1" && u.Hostname() != "localhost") {
		fail("--restore-uri must be mongodb://127.0.0.1 or localhost")
	}
	var m manifest
	b, err := os.ReadFile(filepath.Join(*dir, "manifest.json"))
	if err != nil {
		fail("%v", err)
	}
	if err := json.Unmarshal(b, &m); err != nil {
		fail("manifest: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	client, err := mongo.Connect(ctx, options.Client().ApplyURI(*ruri))
	if err != nil {
		fail("connect local: %v", err)
	}
	defer client.Disconnect(context.Background())
	db := client.Database(*rdb)
	if names, err := db.ListCollectionNames(ctx, bson.M{}); err != nil {
		fail("%v", err)
	} else if len(names) > 0 {
		fail("database %s is not empty", *rdb)
	}

	bad := 0
	for _, cm := range m.Collections {
		got, err := restoreCollection(ctx, db, *dir, cm.Name)
		if err != nil {
			fail("%s: %v", cm.Name, err)
		}
		ok := got.Count == cm.Count && got.SHA256 == cm.SHA256 && strings.Join(got.Indexes, ",") == strings.Join(cm.Indexes, ",")
		mark := "OK  "
		if !ok {
			mark, bad = "FAIL", bad+1
		}
		fmt.Printf("  %s %-28s %7d/%-7d docs  hash %s  indexes %d/%d\n", mark, cm.Name, got.Count, cm.Count,
			map[bool]string{true: "same", false: "DIFFERENT"}[got.SHA256 == cm.SHA256], len(got.Indexes), len(cm.Indexes))
	}
	if bad > 0 {
		fail("%d collection(s) did not restore identically", bad)
	}
	fmt.Printf("restore verified: %d collections of %s (backup from %s) restored identically into local %s\n",
		len(m.Collections), m.DB, m.StartedAt.Format(time.RFC3339), *rdb)
}

func restoreCollection(ctx context.Context, db *mongo.Database, dir, name string) (collManifest, error) {
	cm := collManifest{Name: name, Indexes: []string{}}
	mb, err := os.ReadFile(filepath.Join(dir, name+".metadata.json"))
	if err != nil {
		return cm, err
	}
	var meta struct {
		Indexes []bson.D `bson:"indexes"`
		Options bson.D   `bson:"options"`
	}
	if err := bson.UnmarshalExtJSON(mb, true, &meta); err != nil {
		return cm, fmt.Errorf("metadata: %w", err)
	}
	create := append(bson.D{{Key: "create", Value: name}}, meta.Options...)
	if err := db.RunCommand(ctx, create).Err(); err != nil {
		return cm, fmt.Errorf("create: %w", err)
	}
	f, err := os.Open(filepath.Join(dir, name+".bson"))
	if err != nil {
		return cm, err
	}
	defer f.Close()
	r := bufio.NewReader(f)
	coll := db.Collection(name)
	var batch []any
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		_, err := coll.InsertMany(ctx, batch, options.InsertMany().SetOrdered(true))
		batch = batch[:0]
		return err
	}
	for {
		doc, err := bson.NewFromIOReader(r)
		if err == io.EOF {
			break
		}
		if err != nil {
			return cm, fmt.Errorf("read bson: %w", err)
		}
		batch = append(batch, doc)
		if len(batch) == 500 {
			if err := flush(); err != nil {
				return cm, err
			}
		}
	}
	if err := flush(); err != nil {
		return cm, err
	}
	var specs []bson.D
	for _, ix := range meta.Indexes {
		spec := bson.D{}
		isID := false
		for _, e := range ix {
			if e.Key == "name" && e.Value == "_id_" {
				isID = true
			}
			if e.Key == "v" || e.Key == "ns" {
				continue
			}
			spec = append(spec, e)
		}
		if !isID {
			specs = append(specs, spec)
		}
	}
	if len(specs) > 0 {
		if err := db.RunCommand(ctx, bson.D{{Key: "createIndexes", Value: name}, {Key: "indexes", Value: specs}}).Err(); err != nil {
			return cm, fmt.Errorf("create indexes: %w", err)
		}
	}

	h := sha256.New()
	cur, err := coll.Find(ctx, bson.M{}, options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}))
	if err != nil {
		return cm, err
	}
	for cur.Next(ctx) {
		h.Write(cur.Current)
		cm.Count++
	}
	if err := cur.Err(); err != nil {
		return cm, err
	}
	cm.SHA256 = hex.EncodeToString(h.Sum(nil))
	ic, err := coll.Indexes().List(ctx)
	if err != nil {
		return cm, err
	}
	var idx []bson.D
	if err := ic.All(ctx, &idx); err != nil {
		return cm, err
	}
	cm.Indexes, err = indexSigs(idx)
	return cm, err
}

// indexSigs describes each index by its full spec in canonical Extended
// JSON (name, key order, unique, TTL, …) minus the server-set "v"/"ns", so
// verify catches a changed key order, not just a missing name.
func indexSigs(idx []bson.D) ([]string, error) {
	out := make([]string, 0, len(idx))
	for _, ix := range idx {
		spec := bson.D{}
		for _, e := range ix {
			if e.Key != "v" && e.Key != "ns" {
				spec = append(spec, e)
			}
		}
		b, err := bson.MarshalExtJSON(spec, true, false)
		if err != nil {
			return nil, err
		}
		out = append(out, string(b))
	}
	sort.Strings(out)
	return out, nil
}

// redact strips the URI and its credentials from a driver error message.
func redact(err error, uri string) string {
	msg := strings.ReplaceAll(err.Error(), uri, "<MONGO_URI>")
	_, rest, _ := strings.Cut(uri, "://")
	if i := strings.IndexAny(rest, "/?"); i >= 0 {
		rest = rest[:i]
	}
	if i := strings.LastIndex(rest, "@"); i >= 0 {
		creds, host := rest[:i], rest[i+1:]
		name, pw, _ := strings.Cut(creds, ":")
		for _, s := range []string{pw, name, host} {
			if s == "" {
				continue
			}
			msg = strings.ReplaceAll(msg, s, "<redacted>")
			if dec, err := url.PathUnescape(s); err == nil && dec != s {
				msg = strings.ReplaceAll(msg, dec, "<redacted>")
			}
		}
	} else if rest != "" {
		msg = strings.ReplaceAll(msg, rest, "<redacted>")
	}
	return msg
}

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "dbbackup: "+format+"\n", args...)
	os.Exit(1)
}
