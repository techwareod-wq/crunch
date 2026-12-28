package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"go.mongodb.org/mongo-driver/mongo/readconcern"
	"go.mongodb.org/mongo-driver/mongo/writeconcern"

	"github.com/atharva-ng/crunch/internal/models"
	"github.com/atharva-ng/crunch/internal/warehousehub/changelog"
	"github.com/atharva-ng/crunch/internal/warehousehub/domain"
)

const (
	collWarehouses = "warehouses"
	collRevisions  = "warehouse_revisions"
	collRents      = "warehouse_rents"
	collMedia      = "warehouse_media"
	collNodes      = "attribute_nodes"
	collChangeLog  = "change_log"
	collImportRows = "listing_import_rows"
	collBatches    = "import_batches"
)

func bytesReader(b []byte) io.Reader { return bytes.NewReader(b) }

// state is what the plan depends on in the target database (read-only).
type state struct {
	Snap           *domain.Snapshot // with the import's root fields added
	Nodes          []models.AttributeNode
	Industries     []models.Industry
	RulesVersion   int64
	CatalogVersion int64
	Root           rootChange
	LiveIDs        []primitive.ObjectID
	ByStatus       map[string]int64
	Imported       int64 // docs from an earlier import batch
}

func readState(ctx context.Context) (*state, error) {
	st := &state{ByStatus: map[string]int64{}}
	var err error
	if st.RulesVersion, err = models.GetCounter(ctx, models.CounterRulesVersion); err != nil {
		return nil, err
	}
	if st.CatalogVersion, err = models.GetCounter(ctx, models.CounterCatalogVersion); err != nil {
		return nil, err
	}
	if st.Nodes, err = models.ListAttributeNodes(ctx); err != nil {
		return nil, err
	}
	if st.Industries, err = models.ListIndustries(ctx); err != nil {
		return nil, err
	}
	snap := domain.NewSnapshot(st.RulesVersion, st.Nodes, st.Industries)
	if st.Root, err = addRootFields(snap, st.Nodes, st.Industries); err != nil {
		return nil, err
	}
	nodes := slices.Clone(st.Nodes)
	for i := range nodes {
		if nodes[i].Key == domain.RootKey {
			nodes[i] = st.Root.New
		}
	}
	st.Snap = domain.NewSnapshot(st.RulesVersion, nodes, st.Industries)

	cur, err := models.Collection(collWarehouses).Aggregate(ctx, mongo.Pipeline{
		{{Key: "$group", Value: bson.M{"_id": "$status", "n": bson.M{"$sum": 1}}}}})
	if err != nil {
		return nil, err
	}
	var groups []struct {
		ID string `bson:"_id"`
		N  int64  `bson:"n"`
	}
	if err := cur.All(ctx, &groups); err != nil {
		return nil, err
	}
	for _, g := range groups {
		st.ByStatus[g.ID] = g.N
	}
	ids, err := liveIDs(ctx)
	if err != nil {
		return nil, err
	}
	st.LiveIDs = ids
	if st.Imported, err = models.Collection(collWarehouses).CountDocuments(ctx, bson.M{"import_batch": bson.M{"$exists": true}}); err != nil {
		return nil, err
	}
	return st, nil
}

func liveIDs(ctx context.Context) ([]primitive.ObjectID, error) {
	cur, err := models.Collection(collWarehouses).Find(ctx, bson.M{"status": models.WarehouseLive},
		options.Find().SetProjection(bson.M{"_id": 1}).SetSort(bson.M{"_id": 1}))
	if err != nil {
		return nil, err
	}
	var docs []struct {
		ID primitive.ObjectID `bson:"_id"`
	}
	if err := cur.All(ctx, &docs); err != nil {
		return nil, err
	}
	ids := make([]primitive.ObjectID, len(docs))
	for i, d := range docs {
		ids[i] = d.ID
	}
	return ids, nil
}

// planHash binds an approval to exactly this plan: the CSV bytes, every
// row's decisions, the live listings that would be archived and the
// attribute tree it was checked against.
func planHash(plan []planRow, csvSHA string, st *state) string {
	ids := make([]string, len(st.LiveIDs))
	for i, id := range st.LiveIDs {
		ids[i] = id.Hex()
	}
	b, _ := json.Marshal(map[string]any{"csv": csvSHA, "rows": plan, "live": ids, "rulesVersion": st.RulesVersion,
		"rootVersion": st.Root.Old.Version, "added": st.Root.Added, "heightRule": st.Root.HeightRule, "heightMinFt": heightMinFt})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])[:16]
}

func buildAll(st *state, plan []planRow, batch string, photos map[int]*photo, now time.Time) ([]built, map[int]string) {
	out := make([]built, 0, len(plan))
	errs := map[int]string{}
	for i := range plan {
		p := &plan[i]
		var ph *photo
		if src := photos[p.Row]; src != nil {
			c := *src
			ph = &c
			photos[p.Row] = ph
		}
		b, err := build(st.Snap, p, batch, actor, ph, now)
		if err != nil {
			errs[p.Row] = err.Error()
			continue
		}
		out = append(out, b)
	}
	return out, errs
}

// batchDoc records one import for undo.
type batchDoc struct {
	ID                string                   `bson:"_id"          json:"batch"`
	PlanHash          string                   `bson:"plan_hash"    json:"planHash"`
	At                time.Time                `bson:"at"           json:"at"`
	ArchivedIDs       []primitive.ObjectID     `bson:"archived_ids" json:"archivedIds"`
	InsertedIDs       []primitive.ObjectID     `bson:"inserted_ids" json:"insertedIds"`
	AddedFields       []string                 `bson:"added_fields" json:"addedFields"`
	HeightRuleChanged bool                     `bson:"height_rule_changed" json:"heightRuleChanged"`
	HeightValsBefore  []models.FieldValidation `bson:"height_validations_before,omitempty" json:"heightValidationsBefore,omitempty"`
	MediaKeys         []string                 `bson:"media_keys"   json:"mediaKeys"`
	Live              int                      `bson:"live"         json:"live"`
	Hidden            int                      `bson:"hidden"       json:"hidden"`
	UndoneAt          *time.Time               `bson:"undone_at,omitempty" json:"undoneAt,omitempty"`
}

func archivedBy(batch string) string { return actor + " " + batch }

func logRows(entries []domain.ChangeEntry, at time.Time) ([]any, error) {
	out := make([]any, 0, len(entries))
	for _, e := range entries {
		row, err := changelog.ToRow(e, at)
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, nil
}

func txnOpts() *options.TransactionOptions {
	return options.Transaction().SetReadConcern(readconcern.Snapshot()).SetWriteConcern(writeconcern.Majority())
}

// apply runs the whole change in one transaction: any error (or a failed
// count check) aborts it and nothing is written.
func apply(ctx context.Context, client *mongo.Client, st *state, rows []built, batch, hash string, now time.Time, mediaKeys []string) (*batchDoc, error) {
	who := domain.Actor{Email: actor}
	meta := func(m map[string]any) map[string]any { m["batchId"] = batch; return m }
	planLive, planHidden := 0, 0
	var ws, revs, rents, media, imports []any
	var entries []domain.ChangeEntry
	var inserted []primitive.ObjectID
	for _, b := range rows {
		ws, revs, imports = append(ws, b.Warehouse), append(revs, b.Revision), append(imports, b.Row)
		inserted = append(inserted, b.Warehouse.ID)
		if b.Rent != nil {
			rents = append(rents, *b.Rent)
		}
		if b.Media != nil {
			media = append(media, *b.Media)
		}
		id := b.Warehouse.ID.Hex()
		entries = append(entries,
			domain.ChangeEntry{Entity: domain.EntityWarehouse, EntityID: id, Action: domain.ActionCreate, Actor: who, After: b.Warehouse.Warehouse, Meta: meta(map[string]any{"row": b.Plan.Row})},
			domain.ChangeEntry{Entity: domain.EntityRevision, EntityID: b.Revision.ID.Hex(), Action: domain.ActionCreate, Actor: who, After: b.Revision.WarehouseRevision, Meta: meta(map[string]any{})})
		if b.Plan.Status == models.WarehouseLive {
			planLive++
			entries = append(entries, domain.ChangeEntry{Entity: domain.EntityWarehouse, EntityID: id, Action: domain.ActionBulkApprove, Actor: who,
				After: b.Revision.Content, Meta: meta(map[string]any{"revisionId": b.Revision.ID.Hex(), "version": 1})})
		} else {
			planHidden++
		}
	}
	res := &batchDoc{ID: batch, PlanHash: hash, At: now, InsertedIDs: inserted, AddedFields: st.Root.Added, MediaKeys: mediaKeys,
		HeightRuleChanged: st.Root.HeightRule, HeightValsBefore: st.Root.HeightValsBefore,
		Live: planLive, Hidden: planHidden, ArchivedIDs: st.LiveIDs}
	if res.AddedFields == nil {
		res.AddedFields = []string{}
	}
	if res.MediaKeys == nil {
		res.MediaKeys = []string{}
	}

	sess, err := client.StartSession()
	if err != nil {
		return nil, err
	}
	defer sess.EndSession(context.Background())
	_, err = sess.WithTransaction(ctx, func(sc mongo.SessionContext) (any, error) {
		// 1. Attribute tree: add the staff-only / available-area fields (CAS on version).
		if st.Root.changed() {
			root := st.Root.New
			root.UpdatedBy, root.UpdatedAt = actor, now
			if err := models.ReplaceAttributeNode(sc, &root, st.Root.Old.Version); err != nil {
				return nil, fmt.Errorf("add root fields (someone changed the attribute tree?): %w", err)
			}
			if _, err := models.BumpCounter(sc, models.CounterRulesVersion); err != nil {
				return nil, err
			}
		}
		// 2. Archive every live listing (the same ones the dry run saw).
		ids, err := liveIDs(sc)
		if err != nil {
			return nil, err
		}
		if !slices.Equal(ids, st.LiveIDs) {
			return nil, fmt.Errorf("the live listings changed since the dry run")
		}
		if len(ids) > 0 {
			r, err := models.Collection(collWarehouses).UpdateMany(sc, bson.M{"_id": bson.M{"$in": ids}, "status": models.WarehouseLive},
				bson.M{"$set": bson.M{"status": models.WarehouseArchived, "archived_at": now, "archived_by": archivedBy(batch), "updated_at": now}})
			if err != nil {
				return nil, err
			}
			if r.ModifiedCount != int64(len(ids)) {
				return nil, fmt.Errorf("archived %d of %d live listings", r.ModifiedCount, len(ids))
			}
		}
		// 3. Insert everything.
		for coll, docs := range map[string][]any{collWarehouses: ws, collRevisions: revs, collRents: rents, collMedia: media, collImportRows: imports} {
			if len(docs) == 0 {
				continue
			}
			if _, err := models.Collection(coll).InsertMany(sc, docs); err != nil {
				return nil, fmt.Errorf("insert %s: %w", coll, err)
			}
		}
		// 4. Audit trail.
		all := slices.Clone(entries)
		if st.Root.changed() {
			all = append(all, domain.ChangeEntry{Entity: domain.EntityAttributeDef, EntityID: domain.RootKey, Action: domain.ActionUpdate, Actor: who,
				Before: st.Root.Old, After: st.Root.New, Meta: meta(map[string]any{"added": st.Root.Added, "heightRuleChanged": st.Root.HeightRule})})
		}
		for _, id := range ids {
			all = append(all, domain.ChangeEntry{Entity: domain.EntityWarehouse, EntityID: id.Hex(), Action: domain.ActionArchive, Actor: who, Meta: meta(map[string]any{"reason": "replaced by CSV import"})})
		}
		logs, err := logRows(all, now)
		if err != nil {
			return nil, err
		}
		if _, err := models.Collection(collChangeLog).InsertMany(sc, logs); err != nil {
			return nil, fmt.Errorf("insert change_log: %w", err)
		}
		if _, err := models.BumpCounter(sc, models.CounterCatalogVersion); err != nil {
			return nil, err
		}
		if _, err := models.Collection(collBatches).InsertOne(sc, res); err != nil {
			return nil, err
		}
		// 5. Check the result inside the transaction; a mismatch rolls back.
		return nil, verifyBatch(sc, batch, ids, planLive, planHidden, len(rents), len(media))
	}, txnOpts())
	if err != nil {
		return nil, err
	}
	return res, nil
}

func count(ctx context.Context, coll string, f bson.M) (int64, error) {
	return models.Collection(coll).CountDocuments(ctx, f)
}

func verifyBatch(ctx context.Context, batch string, archived []primitive.ObjectID, live, hidden, rents, media int) error {
	type check struct {
		what string
		coll string
		f    bson.M
		want int
	}
	phone := "live.attributes.warehouse.fields." + fContactPhone + ".v"
	checks := []check{
		{"live listings on the site", collWarehouses, bson.M{"status": models.WarehouseLive}, live},
		{"imported live", collWarehouses, bson.M{"import_batch": batch, "status": models.WarehouseLive}, live},
		{"imported hidden", collWarehouses, bson.M{"import_batch": batch, "status": models.WarehouseUnpublished}, hidden},
		{"old listings archived", collWarehouses, bson.M{"_id": bson.M{"$in": archived}, "status": models.WarehouseArchived, "archived_by": archivedBy(batch)}, len(archived)},
		{"live with a contact phone", collWarehouses, bson.M{"import_batch": batch, "status": models.WarehouseLive, phone: bson.M{"$type": "string", "$ne": ""}}, live},
		{"revisions with a contact phone", collRevisions, bson.M{"import_batch": batch, "content.attributes.warehouse.fields." + fContactPhone + ".v": bson.M{"$type": "string", "$ne": ""}}, live + hidden},
		{"rents", collRents, bson.M{"import_batch": batch}, rents},
		{"photos", collMedia, bson.M{"import_batch": batch}, media},
		{"import rows", collImportRows, bson.M{"batch": batch}, live + hidden},
	}
	for _, c := range checks {
		n, err := count(ctx, c.coll, c.f)
		if err != nil {
			return err
		}
		if n != int64(c.want) {
			return fmt.Errorf("check failed: %s = %d, expected %d", c.what, n, c.want)
		}
	}
	return nil
}

// undo reverses one batch in one transaction: deletes what it inserted,
// puts the listings it archived back live, and removes the root fields it
// added (unless another listing now uses them). Photos are deleted from
// storage after the commit.
func undo(ctx context.Context, client *mongo.Client, batch, out string) error {
	var b batchDoc
	if err := models.Collection(collBatches).FindOne(ctx, bson.M{"_id": batch}).Decode(&b); err != nil {
		return fmt.Errorf("batch %s not found: %w", batch, err)
	}
	if b.UndoneAt != nil {
		return fmt.Errorf("batch %s was already undone at %s", batch, b.UndoneAt.Format(time.RFC3339))
	}
	now := time.Now().UTC()
	who := domain.Actor{Email: actor}
	var report []string
	sess, err := client.StartSession()
	if err != nil {
		return err
	}
	defer sess.EndSession(context.Background())
	_, err = sess.WithTransaction(ctx, func(sc mongo.SessionContext) (any, error) {
		report = report[:0]
		byWH := bson.M{"warehouse_id": bson.M{"$in": b.InsertedIDs}}
		for _, c := range []struct {
			coll string
			f    bson.M
		}{{collRevisions, byWH}, {collRents, byWH}, {collMedia, byWH}, {collImportRows, bson.M{"batch": batch}},
			{collWarehouses, bson.M{"_id": bson.M{"$in": b.InsertedIDs}, "import_batch": batch}}} {
			r, err := models.Collection(c.coll).DeleteMany(sc, c.f)
			if err != nil {
				return nil, err
			}
			report = append(report, fmt.Sprintf("deleted %d from %s", r.DeletedCount, c.coll))
		}
		r, err := models.Collection(collWarehouses).UpdateMany(sc,
			bson.M{"_id": bson.M{"$in": b.ArchivedIDs}, "status": models.WarehouseArchived, "archived_by": archivedBy(batch)},
			bson.M{"$set": bson.M{"status": models.WarehouseLive, "updated_at": now}, "$unset": bson.M{"archived_at": "", "archived_by": ""}})
		if err != nil {
			return nil, err
		}
		report = append(report, fmt.Sprintf("restored %d of %d archived listings to live", r.ModifiedCount, len(b.ArchivedIDs)))
		var entries []domain.ChangeEntry
		for _, id := range b.ArchivedIDs {
			entries = append(entries, domain.ChangeEntry{Entity: domain.EntityWarehouse, EntityID: id.Hex(), Action: domain.ActionRestore, Actor: who, Meta: map[string]any{"undoBatch": batch}})
		}
		for _, id := range b.InsertedIDs {
			entries = append(entries, domain.ChangeEntry{Entity: domain.EntityWarehouse, EntityID: id.Hex(), Action: domain.ActionDelete, Actor: who, Meta: map[string]any{"undoBatch": batch}})
		}
		if len(b.AddedFields) > 0 || b.HeightRuleChanged {
			nodes, err := models.ListAttributeNodes(sc)
			if err != nil {
				return nil, err
			}
			inds, err := models.ListIndustries(sc)
			if err != nil {
				return nil, err
			}
			ri := slices.IndexFunc(nodes, func(n models.AttributeNode) bool { return n.Key == domain.RootKey })
			old := nodes[ri]
			upd := old.Clone()
			var removed, kept []string
			for _, k := range b.AddedFields {
				used, err := count(sc, collWarehouses, bson.M{"live.attributes.warehouse.fields." + k: bson.M{"$exists": true}})
				if err != nil {
					return nil, err
				}
				usedRev, err := count(sc, collRevisions, bson.M{"content.attributes.warehouse.fields." + k: bson.M{"$exists": true}})
				if err != nil {
					return nil, err
				}
				if used+usedRev > 0 {
					kept = append(kept, k)
					continue
				}
				upd.Fields = slices.DeleteFunc(upd.Fields, func(f models.AttributeField) bool { return f.Key == k })
				removed = append(removed, k)
			}
			heightRestored := false
			if b.HeightRuleChanged {
				if h, ok := upd.Field("height"); ok {
					h.Validations = append([]models.FieldValidation{}, b.HeightValsBefore...)
					heightRestored = true
				}
			}
			if len(removed) > 0 || heightRestored {
				ver, _ := models.GetCounter(sc, models.CounterRulesVersion)
				v, err := domain.ValidateNode(domain.NewSnapshot(ver, nodes, inds), upd)
				if err != nil {
					return nil, err
				}
				v.ID, v.Version, v.UpdatedBy, v.UpdatedAt = old.ID, old.Version+1, actor, now
				if err := models.ReplaceAttributeNode(sc, &v, old.Version); err != nil {
					return nil, err
				}
				if _, err := models.BumpCounter(sc, models.CounterRulesVersion); err != nil {
					return nil, err
				}
				entries = append(entries, domain.ChangeEntry{Entity: domain.EntityAttributeDef, EntityID: domain.RootKey, Action: domain.ActionUpdate, Actor: who,
					Before: old, After: v, Meta: map[string]any{"undoBatch": batch, "removed": removed, "heightRuleRestored": heightRestored}})
			}
			report = append(report, fmt.Sprintf("root fields removed: %v, kept (still in use): %v; height rule restored: %v", removed, kept, heightRestored))
		}
		logs, err := logRows(entries, now)
		if err != nil {
			return nil, err
		}
		if len(logs) > 0 {
			if _, err := models.Collection(collChangeLog).InsertMany(sc, logs); err != nil {
				return nil, err
			}
		}
		if _, err := models.BumpCounter(sc, models.CounterCatalogVersion); err != nil {
			return nil, err
		}
		_, err = models.Collection(collBatches).UpdateOne(sc, bson.M{"_id": batch}, bson.M{"$set": bson.M{"undone_at": now}})
		return nil, err
	}, txnOpts())
	if err != nil {
		return err
	}
	sort.Strings(report)
	for _, l := range report {
		fmt.Println("  " + l)
	}
	if len(b.MediaKeys) > 0 {
		deletePhotos(context.Background(), mediaTargetFromEnv(), b.MediaKeys)
		fmt.Printf("  asked storage to delete %d photos\n", len(b.MediaKeys))
	}
	_ = os.WriteFile(filepath.Join(out, "undo-"+batch+".txt"), []byte(fmt.Sprintln(report)), 0o600)
	fmt.Printf("UNDONE batch %s\n", batch)
	return nil
}
