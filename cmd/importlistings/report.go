package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/atharva-ng/crunch/internal/models"
)

func rowsList(rs []int) string {
	sort.Ints(rs)
	s := make([]string, len(rs))
	for i, r := range rs {
		s[i] = fmt.Sprint(r)
	}
	return strings.Join(s, ", ")
}

func areaText(a *models.Area) string {
	if a == nil {
		return ""
	}
	u := map[string]string{"sqft": "sq ft", "sqm": "sq m"}[a.Unit]
	return fmt.Sprintf("%g %s", a.Value, u)
}

func md(s string) string {
	return strings.NewReplacer("|", "\\|", "\n", " ", "\r", "").Replace(s)
}

// writeReport writes report.md and plan.json to dir and prints the summary.
// The report holds contact numbers: it stays on this machine (dir is 0700).
func writeReport(dir, db, host string, st *state, plan []planRow, rows []built, buildErrs map[int]string,
	photos map[int]*photo, photoErrs map[int]string, media mediaTarget, skipPhotos bool, hash string) string {
	var b strings.Builder
	w := func(f string, a ...any) { fmt.Fprintf(&b, f+"\n", a...) }

	var overridden []int
	var hidden, defaulted, generated, unclear, noAddr, noLoc, noArea, noRent, flagged []int
	rentKinds := map[string]int{}
	live := 0
	for _, p := range plan {
		if p.Hidden {
			hidden = append(hidden, p.Row)
		} else {
			live++
		}
		if p.PhoneDefaulted {
			defaulted = append(defaulted, p.Row)
		}
		if p.ContactOverride {
			overridden = append(overridden, p.Row)
		}
		if p.NameSource != "CSV" {
			generated = append(generated, p.Row)
		}
		if p.RentUnclear != "" {
			unclear = append(unclear, p.Row)
		}
		if p.Address == nil {
			noAddr = append(noAddr, p.Row)
		}
		if p.Location == nil {
			noLoc = append(noLoc, p.Row)
		}
		if p.TotalArea == nil {
			noArea = append(noArea, p.Row)
		}
		if p.Rent == nil {
			noRent = append(noRent, p.Row)
		} else {
			rentKinds[p.Rent.Basis]++
		}
		if len(p.Flags) > 0 {
			flagged = append(flagged, p.Row)
		}
	}

	w("# Listings import: DRY RUN (nothing written)")
	w("")
	w("Plan hash: `%s`", hash)
	w("")
	w("## Target")
	w("- database: %s (%s)", db, host)
	w("- listings now: %v", st.ByStatus)
	w("- live listings that would be ARCHIVED (not deleted): %d", len(st.LiveIDs))
	w("- earlier imports in this database: %d docs", st.Imported)
	w("- attribute tree rulesVersion %d; root fields to add: %v; height minimum changed to %g ft: %v", st.RulesVersion, st.Root.Added, heightMinFt, st.Root.HeightRule)
	w("")
	w("## Totals")
	w("- CSV rows: %d — all imported, none skipped", len(plan))
	w("- go live: %d", live)
	w("- hidden (unpublished, \"(fake)\"/\"(aspirational)\"): %d — rows %s", len(hidden), rowsList(hidden))
	w("- names made up from area/city/state: %d — rows %s", len(generated), rowsList(generated))
	w("- contact from the %s rule (%s, %s): %d — rows %s", contactRules.overrideSource, contactRules.overridePerson, contactRules.overridePhone, len(overridden), rowsList(overridden))
	w("- contact phone was blank → %s: %d — rows %s", contactRules.fallbackPhone, len(defaulted), rowsList(defaulted))
	w("- rent stored: %v; empty: %d (rows %s)", rentKinds, len(noRent), rowsList(noRent))
	w("- rent unclear → staff note only: %d — rows %s", len(unclear), rowsList(unclear))
	w("- address not stored (no street line or no city): %d — rows %s", len(noAddr), rowsList(noAddr))
	w("- no map pin: %d; no total area: %d", len(noLoc), len(noArea))
	if skipPhotos {
		w("- photos: skipped (--skip-photos)")
	} else {
		w("- photos: %d ready to copy, %d failed", len(photos), len(photoErrs))
		if p := media.problems(); len(p) > 0 {
			w("- PHOTO STORAGE PROBLEM: %s", strings.Join(p, "; "))
		} else {
			w("- photo storage: bucket %s, served from %s", media.Bucket, media.BaseURL)
		}
	}
	w("- rows that would fail to save: %d", len(buildErrs))
	w("")
	if len(buildErrs) > 0 || len(photoErrs) > 0 {
		w("## Problems")
		keys := []int{}
		for r := range buildErrs {
			keys = append(keys, r)
		}
		sort.Ints(keys)
		for _, r := range keys {
			w("- row %d: %s", r, buildErrs[r])
		}
		keys = keys[:0]
		for r := range photoErrs {
			keys = append(keys, r)
		}
		sort.Ints(keys)
		for _, r := range keys {
			w("- row %d photo: %s", r, photoErrs[r])
		}
		w("")
	}
	w("## Unclear rents (kept as a staff note, rent left empty)")
	for _, p := range plan {
		if p.RentUnclear != "" {
			w("- row %d: %s", p.Row, p.RentUnclear)
		}
	}
	w("")
	w("## Things to check, by row")
	for _, p := range plan {
		if len(p.Flags) > 0 {
			w("- row %d (%s): %s", p.Row, md(p.Name), strings.Join(p.Flags, "; "))
		}
	}
	w("")
	w("## All rows")
	w("Row = data row (row 1 is the first row under the header). Phone and notes are staff-only.")
	w("")
	w("| Row | Status | Name | Name from | City | Rent | Contact phone | Total area | Available | Height | Photo | Staff notes |")
	w("|---|---|---|---|---|---|---|---|---|---|---|---|")
	for _, p := range plan {
		city := ""
		if p.Address != nil {
			city = p.Address.City
		}
		ht := ""
		if p.HeightFt != nil {
			ht = fmt.Sprintf("%g ft", *p.HeightFt)
		}
		ph := ""
		switch {
		case p.ImageURL == "":
		case photos[p.Row] != nil:
			ph = "yes"
		case photoErrs[p.Row] != "":
			ph = "FAILED"
		default:
			ph = "not checked"
		}
		phone := p.ContactPhone
		if p.PhoneDefaulted {
			phone += " (default)"
		}
		if p.ContactOverride {
			phone += " (" + p.ContactPerson + ")"
		}
		status := "live"
		if p.Hidden {
			status = "HIDDEN"
		}
		w("| %d | %s | %s | %s | %s | %s | %s | %s | %s | %s | %s | %d |", p.Row, status, md(p.Name), p.NameSource, md(city),
			md(p.RentText), md(phone), areaText(p.TotalArea), areaText(p.AvailableArea), ht, ph, len(p.Notes))
	}
	path := filepath.Join(dir, "report.md")
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		fail("write report: %v", err)
	}
	pj, _ := json.MarshalIndent(plan, "", "  ")
	_ = os.WriteFile(filepath.Join(dir, "plan.json"), pj, 0o600)

	// Console: the summary only (the table and phones stay in the file).
	head, _, _ := strings.Cut(b.String(), "## Unclear rents")
	fmt.Print(head)
	return path
}
