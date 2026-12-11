package main

import (
	"context"
	"fmt"
	"slices"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"

	"github.com/atharva-ng/crunch/internal/models"
	"github.com/atharva-ng/crunch/internal/warehousehub/domain"
)

// Collection names (unexported in models).
const (
	collWarehouses     = "warehouses"
	collRevisions      = "warehouse_revisions"
	collRents          = "warehouse_rents"
	collMedia          = "warehouse_media"
	collAttributeNodes = "attribute_nodes"
	collIndustries     = "industries"
)

// seedFilter matches seed listings only: both markers must hold.
func seedFilter() bson.M {
	return bson.M{"seed": true, "name": bson.M{"$regex": "^" + namePrefix}}
}

// loadSnapshot reads the rules the way attributeService's store does.
func loadSnapshot(ctx context.Context) (*domain.Snapshot, error) {
	v, err := models.GetCounter(ctx, models.CounterRulesVersion)
	if err != nil {
		return nil, fmt.Errorf("read rulesVersion: %w", err)
	}
	nodes, err := models.ListAttributeNodes(ctx)
	if err != nil {
		return nil, fmt.Errorf("load attribute_nodes: %w", err)
	}
	inds, err := models.ListIndustries(ctx)
	if err != nil {
		return nil, fmt.Errorf("load industries: %w", err)
	}
	return domain.NewSnapshot(v, nodes, inds), nil
}

// ensureTree adds the seed tree and industries that are missing (validated
// like the attributes API does) and bumps rulesVersion when it added any.
// A key that exists but wasn't written by the seed is a conflict: the seed
// never edits a real tree. In dry-run nothing is written and the returned
// snapshot is the would-be one.
func ensureTree(ctx context.Context, dryRun bool) (*domain.Snapshot, int, error) {
	snap, err := loadSnapshot(ctx)
	if err != nil {
		return nil, 0, err
	}
	if _, ok := snap.Node(domain.RootKey); !ok {
		return nil, 0, fmt.Errorf("the Warehouse root node is missing: start the service once against this database so it bootstraps")
	}
	nodes, err := models.ListAttributeNodes(ctx)
	if err != nil {
		return nil, 0, err
	}
	inds, err := models.ListIndustries(ctx)
	if err != nil {
		return nil, 0, err
	}
	byKey := map[string]models.AttributeNode{}
	for _, n := range nodes {
		byKey[n.Key] = n
	}
	added := 0
	now := time.Now().UTC()
	if nodes, added, err = ensureRootFields(ctx, snap, nodes, inds, now, dryRun); err != nil {
		return nil, 0, err
	}
	for _, n := range seedTree() {
		if old, ok := byKey[n.Key]; ok {
			if old.UpdatedBy != seedActor {
				return nil, 0, fmt.Errorf("attribute node %q already exists and was not created by the seed: refusing to touch it", n.Key)
			}
			continue
		}
		cur := domain.NewSnapshot(snap.Version, nodes, inds)
		v, err := domain.ValidateNode(cur, n)
		if err != nil {
			return nil, 0, fmt.Errorf("seed node %q: %w", n.Key, err)
		}
		v.Version, v.UpdatedBy, v.UpdatedAt = 1, seedActor, now
		if !dryRun {
			if err := models.InsertAttributeNode(ctx, &v); err != nil {
				return nil, 0, fmt.Errorf("insert node %q: %w", n.Key, err)
			}
		}
		nodes = append(nodes, v)
		byKey[v.Key] = v
		added++
	}
	indByKey := map[string]models.Industry{}
	for _, i := range inds {
		indByKey[i.Key] = i
	}
	for _, ind := range seedIndustries() {
		if old, ok := indByKey[ind.Key]; ok {
			if old.UpdatedBy != seedActor {
				return nil, 0, fmt.Errorf("industry %q already exists and was not created by the seed: refusing to touch it", ind.Key)
			}
			continue
		}
		v, err := domain.ValidateIndustry(domain.NewSnapshot(snap.Version, nodes, inds), ind)
		if err != nil {
			return nil, 0, fmt.Errorf("seed industry %q: %w", ind.Key, err)
		}
		v.Version, v.UpdatedBy, v.UpdatedAt = 1, seedActor, now
		if !dryRun {
			if err := models.InsertIndustry(ctx, &v); err != nil {
				return nil, 0, fmt.Errorf("insert industry %q: %w", ind.Key, err)
			}
		}
		inds = append(inds, v)
		added++
	}
	version := snap.Version
	if added > 0 {
		if dryRun {
			version++
		} else if version, err = models.BumpCounter(ctx, models.CounterRulesVersion); err != nil {
			return nil, 0, fmt.Errorf("bump rulesVersion: %w", err)
		}
	}
	return domain.NewSnapshot(version, nodes, inds), added, nil
}

// ensureRootFields adds the seed root fields the Warehouse root lacks (as
// the attributes API's field create would: validated, version-checked
// replace). A field that already exists must have the same type and at least
// the seed's options; otherwise the seed refuses rather than edit it. Returns
// nodes with the root updated and how many fields were added.
func ensureRootFields(ctx context.Context, snap *domain.Snapshot, nodes []models.AttributeNode, inds []models.Industry,
	now time.Time, dryRun bool) ([]models.AttributeNode, int, error) {
	ri := slices.IndexFunc(nodes, func(n models.AttributeNode) bool { return n.Key == domain.RootKey })
	old := nodes[ri]
	upd := old.Clone()
	added := 0
	for _, f := range seedRootFields() {
		if cur, ok := upd.Field(f.Key); ok {
			missingOpt := slices.ContainsFunc(f.Options, func(o models.FieldOption) bool { return !cur.HasOption(o.Key) })
			if cur.Type != f.Type || missingOpt {
				return nil, 0, fmt.Errorf("root field %s.%s already exists with a different type or options: refusing to touch it", domain.RootKey, f.Key)
			}
			continue
		}
		upd.Fields = append(upd.Fields, f)
		added++
	}
	if added == 0 {
		return nodes, 0, nil
	}
	v, err := domain.ValidateNode(domain.NewSnapshot(snap.Version, nodes, inds), upd)
	if err != nil {
		return nil, 0, fmt.Errorf("seed root fields: %w", err)
	}
	v.Version, v.UpdatedBy, v.UpdatedAt = old.Version+1, seedActor, now
	if !dryRun {
		if err := models.ReplaceAttributeNode(ctx, &v, old.Version); err != nil {
			return nil, 0, fmt.Errorf("add root fields: %w", err)
		}
	}
	out := slices.Clone(nodes)
	out[ri] = v
	return out, added, nil
}

// targetCounts returns the document count of `warehouses` and how many of
// them are TEST- docs (by name, with or without the seed flag). Read-only.
func targetCounts(ctx context.Context) (total, test int64, err error) {
	if total, err = models.Collection(collWarehouses).CountDocuments(ctx, bson.M{}); err != nil {
		return 0, 0, err
	}
	test, err = models.Collection(collWarehouses).CountDocuments(ctx, bson.M{"name": bson.M{"$regex": "^" + namePrefix}})
	return total, test, err
}

func countSeed(ctx context.Context) (int64, error) {
	return models.Collection(collWarehouses).CountDocuments(ctx, seedFilter())
}

// insertBuilt writes warehouses, revisions and rents, then bumps
// catalogVersion (the public map cache key, as approve does).
func insertBuilt(ctx context.Context, docs []built) error {
	var ws, revs, rents []any
	for _, b := range docs {
		ws = append(ws, b.Warehouse)
		revs = append(revs, b.Revision)
		if b.Rent != nil {
			rents = append(rents, *b.Rent)
		}
	}
	if _, err := models.Collection(collWarehouses).InsertMany(ctx, ws); err != nil {
		return fmt.Errorf("insert warehouses: %w", err)
	}
	if _, err := models.Collection(collRevisions).InsertMany(ctx, revs); err != nil {
		return fmt.Errorf("insert revisions: %w", err)
	}
	if len(rents) > 0 {
		if _, err := models.Collection(collRents).InsertMany(ctx, rents); err != nil {
			return fmt.Errorf("insert rents: %w", err)
		}
	}
	if _, err := models.BumpCounter(ctx, models.CounterCatalogVersion); err != nil {
		return fmt.Errorf("bump catalogVersion: %w", err)
	}
	return nil
}

type deleteReport struct {
	Warehouses, Revisions, Rents, Media, Nodes, Industries int64
}

// deleteSeed removes the seed listings and everything hanging off them by
// warehouse id; withTree also removes the seed tree and industries (only
// docs the seed wrote, and only once no listing uses those nodes).
func deleteSeed(ctx context.Context, dryRun, withTree bool) (deleteReport, error) {
	var rep deleteReport
	rows, err := models.Collection(collWarehouses).Find(ctx, seedFilter())
	if err != nil {
		return rep, err
	}
	var ids []primitive.ObjectID
	for rows.Next(ctx) {
		var d struct {
			ID primitive.ObjectID `bson:"_id"`
		}
		if err := rows.Decode(&d); err != nil {
			return rep, err
		}
		ids = append(ids, d.ID)
	}
	if err := rows.Err(); err != nil {
		return rep, err
	}
	byWarehouse := bson.M{"warehouse_id": bson.M{"$in": ids}}
	nodeFilter := bson.M{"key": bson.M{"$in": seedNodeKeys()}, "updated_by": seedActor}
	indFilter := bson.M{"key": bson.M{"$in": seedIndustryKeys()}, "updated_by": seedActor}

	if dryRun {
		rep.Warehouses = int64(len(ids))
		if len(ids) > 0 {
			for coll, n := range map[string]*int64{collRevisions: &rep.Revisions, collRents: &rep.Rents, collMedia: &rep.Media} {
				if *n, err = models.Collection(coll).CountDocuments(ctx, byWarehouse); err != nil {
					return rep, err
				}
			}
		}
		if withTree {
			if rep.Nodes, err = models.Collection(collAttributeNodes).CountDocuments(ctx, nodeFilter); err != nil {
				return rep, err
			}
			if rep.Industries, err = models.Collection(collIndustries).CountDocuments(ctx, indFilter); err != nil {
				return rep, err
			}
		}
		return rep, nil
	}

	if len(ids) > 0 {
		for coll, n := range map[string]*int64{collRevisions: &rep.Revisions, collRents: &rep.Rents, collMedia: &rep.Media} {
			res, err := models.Collection(coll).DeleteMany(ctx, byWarehouse)
			if err != nil {
				return rep, fmt.Errorf("delete %s: %w", coll, err)
			}
			*n = res.DeletedCount
		}
		f := seedFilter()
		f["_id"] = bson.M{"$in": ids}
		res, err := models.Collection(collWarehouses).DeleteMany(ctx, f)
		if err != nil {
			return rep, fmt.Errorf("delete warehouses: %w", err)
		}
		rep.Warehouses = res.DeletedCount
		if _, err := models.BumpCounter(ctx, models.CounterCatalogVersion); err != nil {
			return rep, fmt.Errorf("bump catalogVersion: %w", err)
		}
	}
	if !withTree {
		return rep, nil
	}
	held, err := models.CountWarehousesHolding(ctx, seedNodeKeys())
	if err != nil {
		return rep, err
	}
	if held > 0 {
		return rep, fmt.Errorf("%d non-seed listing(s) still use the seed attribute nodes: tree left in place", held)
	}
	res, err := models.Collection(collIndustries).DeleteMany(ctx, indFilter)
	if err != nil {
		return rep, fmt.Errorf("delete industries: %w", err)
	}
	rep.Industries = res.DeletedCount
	res, err = models.Collection(collAttributeNodes).DeleteMany(ctx, nodeFilter)
	if err != nil {
		return rep, fmt.Errorf("delete attribute nodes: %w", err)
	}
	rep.Nodes = res.DeletedCount
	if rep.Nodes+rep.Industries > 0 {
		if _, err := models.BumpCounter(ctx, models.CounterRulesVersion); err != nil {
			return rep, fmt.Errorf("bump rulesVersion: %w", err)
		}
	}
	return rep, nil
}
