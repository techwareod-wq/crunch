package main

import (
	"encoding/csv"
	"fmt"
	"io"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/atharva-ng/crunch/internal/models"
	"github.com/atharva-ng/crunch/internal/warehousehub/domain"
)

// contactRules come from flags (never hard-coded: the repo is shared).
// fallbackPhone is given to rows with a blank Contact Phone; rows whose
// Source File is overrideSource get overridePerson / overridePhone.
var contactRules struct {
	fallbackPhone  string
	overrideSource string
	overridePerson string
	overridePhone  string
}

// cell is one CSV column of a row, kept in file order.
type cell struct {
	Col string `json:"col" bson:"col"`
	Val string `json:"val" bson:"val"`
}

// planRow is what one CSV row becomes. Everything is decided here, before
// any database is touched; build turns it into documents.
type planRow struct {
	Row        int    `json:"row"`  // 1 = first data row
	Line       int    `json:"line"` // spreadsheet line (header = 1)
	RecordType string `json:"recordType"`
	Hidden     bool   `json:"hidden"`
	Status     string `json:"status"`

	Name       string `json:"name"`
	NameSource string `json:"nameSource"`

	Description   string           `json:"description,omitempty"`
	Address       *models.Address  `json:"address,omitempty"`
	Location      *models.Location `json:"location,omitempty"`
	TotalArea     *models.Area     `json:"totalArea,omitempty"`
	AvailableArea *models.Area     `json:"availableArea,omitempty"`
	Rent          *models.Money    `json:"rent,omitempty"`
	RentText      string           `json:"rentText"`
	HeightFt      *float64         `json:"heightFt,omitempty"`
	Type          string           `json:"type,omitempty"`
	ColdStorage   bool             `json:"coldStorage,omitempty"`
	Temperature   string           `json:"temperature,omitempty"`

	ContactPhone    string `json:"contactPhone"`
	PhoneDefaulted  bool   `json:"phoneDefaulted"`
	ContactOverride bool   `json:"contactOverride,omitempty"`
	ContactPerson   string `json:"contactPerson,omitempty"`
	ContactEmail    string `json:"contactEmail,omitempty"`

	ImageURL string `json:"imageUrl,omitempty"`

	// Notes go into the staff-only import_notes field (admin only).
	Notes []string `json:"notes,omitempty"`
	// Flags are for the dry-run report only: things to check.
	Flags []string `json:"flags,omitempty"`
	// RentUnclear is set when a rent was found but its unit/period is not
	// clear; it is kept only as a staff note.
	RentUnclear string `json:"rentUnclear,omitempty"`

	Raw []cell `json:"-"`
}

func (p *planRow) note(format string, a ...any) { p.Notes = append(p.Notes, fmt.Sprintf(format, a...)) }
func (p *planRow) flag(format string, a ...any) { p.Flags = append(p.Flags, fmt.Sprintf(format, a...)) }

// readCSV reads every row; a short row is padded, never skipped.
func readCSV(r io.Reader) ([]string, [][]string, error) {
	cr := csv.NewReader(r)
	cr.FieldsPerRecord = -1
	cr.LazyQuotes = true
	all, err := cr.ReadAll()
	if err != nil {
		return nil, nil, err
	}
	if len(all) < 2 {
		return nil, nil, fmt.Errorf("no data rows")
	}
	head := all[0]
	if len(head) > 0 {
		head[0] = strings.TrimPrefix(head[0], "\ufeff")
	}
	for i := range head {
		head[i] = strings.TrimSpace(head[i])
	}
	rows := all[1:]
	for i := range rows {
		for len(rows[i]) < len(head) {
			rows[i] = append(rows[i], "")
		}
	}
	return head, rows, nil
}

type rowView struct {
	idx  map[string]int
	vals []string
}

func (r rowView) get(col string) string {
	i, ok := r.idx[col]
	if !ok || i >= len(r.vals) {
		return ""
	}
	return strings.TrimSpace(r.vals[i])
}

// requiredColumns must exist in the header (the mapping depends on them).
var requiredColumns = []string{
	"Organisation / Name", "City", "State", "Pincode", "Address", "Full Address", "Cluster", "Latitude", "Longitude",
	"Rent / Commercials (Display)", "Rate (Rs/SqFt)", "Rent Per SqM Week (Rs)", "Rent Per Container Week (Rs)",
	"Rent Period", "Rent Unit", "Price (original)", "Total Area (SqFt)", "Available Area (SqFt)", "Total Area (SqM)",
	"Available Area (SqM)", "Capacity Value", "Capacity Type", "Ceiling Height", "Category", "Warehouse Category",
	"Temperature Range", "Description", "Contact Person", "Contact Phone", "Contact Email", "Image URL", "Record Type",
	"Review Flag", "Source Name",
}

// makePlan turns every CSV row into a planRow. It never drops a row.
func makePlan(head []string, rows [][]string) ([]planRow, error) {
	idx := map[string]int{}
	for i, h := range head {
		if _, dup := idx[h]; dup {
			return nil, fmt.Errorf("column %q appears twice", h)
		}
		idx[h] = i
	}
	for _, c := range requiredColumns {
		if _, ok := idx[c]; !ok {
			return nil, fmt.Errorf("column %q is missing from the CSV", c)
		}
	}
	out := make([]planRow, 0, len(rows))
	for i, vals := range rows {
		r := rowView{idx: idx, vals: vals}
		p := planRow{Row: i + 1, Line: i + 2, RecordType: r.get("Record Type")}
		for j, h := range head {
			p.Raw = append(p.Raw, cell{Col: h, Val: vals[j]})
		}
		planOne(&p, r)
		out = append(out, p)
	}
	return out, nil
}

var hiddenMarker = regexp.MustCompile(`(?i)\((fake|aspirational)\)`)

// contactCols are never searched for markers or copied into public text.
func isContactCol(col string) bool {
	c := strings.ToLower(col)
	return strings.Contains(c, "phone") || strings.Contains(c, "email") || strings.Contains(c, "contact") || strings.Contains(c, "person")
}

func planOne(p *planRow, r rowView) {
	// Hidden rows: "(fake)" / "(aspirational)" anywhere outside contact columns.
	for _, c := range p.Raw {
		if !isContactCol(c.Col) && hiddenMarker.MatchString(c.Val) {
			p.Hidden = true
			break
		}
	}
	p.Status = models.WarehouseLive
	if p.Hidden {
		p.Status = models.WarehouseUnpublished
	}

	planAddress(p, r)
	planName(p, r)
	planDescription(p, r)
	planLocation(p, r)
	planAreas(p, r)
	planRent(p, r)
	planHeight(p, r)
	planCategory(p, r)

	p.ContactPhone = r.get("Contact Phone")
	p.ContactPerson = r.get("Contact Person")
	if cr := contactRules; cr.overrideSource != "" && strings.EqualFold(r.get("Source File"), cr.overrideSource) {
		if r.get("Contact Phone") != "" || r.get("Contact Person") != "" {
			p.flag("sheet contact replaced by the %s contact", cr.overrideSource)
		}
		p.ContactPerson, p.ContactPhone, p.ContactOverride = cr.overridePerson, cr.overridePhone, true
	} else if p.ContactPhone == "" {
		p.ContactPhone, p.PhoneDefaulted = contactRules.fallbackPhone, true
	} else if len(digitsOnly(p.ContactPhone)) > 13 || strings.IndexFunc(p.ContactPhone, unicode.IsLetter) >= 0 {
		p.flag("Contact Phone holds more than one number or a name: kept exactly as written")
	}
	p.ContactEmail = r.get("Contact Email")
	p.ImageURL = r.get("Image URL")
	if p.ImageURL != "" {
		p.note("Photo (original link): %s", p.ImageURL)
	}

	// Business facts with no field on the site: kept for staff in import_notes.
	for _, c := range []string{"Facilities", "Industries", "Docks", "Product Suitability", "Lease Type", "Term Type", "Lister Type", "Website"} {
		if v := r.get(c); v != "" && v != "0" {
			p.note("%s: %s", c, v)
		}
	}
}

func digitsOnly(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, s)
}

// --- address and name ---

var trailingDigits = regexp.MustCompile(`\s*\d+$`)

// cleanArea drops a trailing sheet counter ("Bhiwandi-Mumbai4" → "Bhiwandi-Mumbai").
func cleanArea(s string) string { return strings.TrimSpace(trailingDigits.ReplaceAllString(s, "")) }

var indianStates = map[string]bool{}

func init() {
	for _, s := range []string{"andhra pradesh", "arunachal pradesh", "assam", "bihar", "chhattisgarh", "goa", "gujarat",
		"haryana", "himachal pradesh", "jharkhand", "karnataka", "kerala", "madhya pradesh", "maharashtra", "manipur",
		"meghalaya", "mizoram", "nagaland", "odisha", "punjab", "rajasthan", "sikkim", "tamil nadu", "telangana", "tripura",
		"uttar pradesh", "uttarakhand", "west bengal", "jammu and kashmir", "ladakh"} {
		indianStates[s] = true
	}
}

func planAddress(p *planRow, r rowView) {
	line1, line1Src := r.get("Address"), "Address"
	if line1 == "" {
		line1, line1Src = r.get("Full Address"), "Full Address"
	}
	city, state, pin := r.get("City"), r.get("State"), r.get("Pincode")
	if indianStates[strings.ToLower(city)] {
		p.flag("City is %q, which is a state name", city)
	}
	if pin != "" && !regexp.MustCompile(`^\d{6}$`).MatchString(strings.ReplaceAll(pin, " ", "")) {
		p.flag("Pincode %q is not 6 digits", pin)
	}
	locality := cleanArea(r.get("Cluster"))
	if locality != "" && looksLikePerson(locality, r) {
		p.flag("Cluster %q looks like a person's name: not used", locality)
		locality = ""
	}
	if line1 == "" || city == "" {
		missing := []string{}
		if line1 == "" {
			missing = append(missing, "street address")
		}
		if city == "" {
			missing = append(missing, "city")
		}
		p.flag("ADDRESS NOT STORED: the site needs a street line and a city; this row has no %s", strings.Join(missing, " and no "))
		parts := []string{}
		for _, s := range []string{line1, locality, city, state, pin} {
			if s != "" {
				parts = append(parts, s)
			}
		}
		if len(parts) > 0 {
			p.note("Address (incomplete, not shown on the site): %s", strings.Join(parts, ", "))
		}
		return
	}
	if len([]rune(line1)) > domain.MaxTextLen {
		p.flag("%s is longer than %d characters: cut at %d", line1Src, domain.MaxTextLen, domain.MaxTextLen)
		p.note("Full street address: %s", line1)
		line1 = string([]rune(line1)[:domain.MaxTextLen])
	}
	p.Address = &models.Address{Line1: line1, Locality: locality, City: city, Region: state, PostalCode: strings.ReplaceAll(pin, " ", ""), Country: "IN"}
}

var blankNames = map[string]bool{"": true, "na": true, "n/a": true, "-": true, ".": true, "nil": true, "none": true}

func planName(p *planRow, r rowView) {
	raw := r.get("Organisation / Name")
	switch {
	case blankNames[strings.ToLower(raw)]:
	case looksLikePerson(hiddenMarker.ReplaceAllString(raw, ""), r):
		p.flag("CSV name %q looks like a person's name: replaced", raw)
	default:
		p.Name, p.NameSource = raw, "CSV"
		return
	}
	area, src := "", ""
	if p.Address != nil && p.Address.Locality != "" {
		area, src = p.Address.Locality, "Cluster"
	} else if loc := cleanArea(r.get("Cluster")); loc != "" && !looksLikePerson(loc, r) {
		area, src = loc, "Cluster"
	}
	if area == "" {
		if c := r.get("City"); c != "" {
			area, src = c, "City"
		} else if s := r.get("State"); s != "" {
			area, src = s, "State"
		}
	}
	if area == "" {
		p.Name, p.NameSource = "Warehouse", "nothing to name it after"
		p.flag("no name, area, city or state: named just \"Warehouse\"")
		return
	}
	p.Name, p.NameSource = "Warehouse in "+area, "made from "+src
}

// looksLikePerson: every word of s (3+ letters) is a word of the row's
// Contact Person or Source Name, or the Review Flag says so.
func looksLikePerson(s string, r rowView) bool {
	words := nameWords(s)
	if len(words) == 0 {
		return false
	}
	people := map[string]bool{}
	for _, c := range []string{"Contact Person", "Source Name"} {
		for _, w := range nameWords(r.get(c)) {
			people[w] = true
		}
	}
	for _, w := range words {
		if !people[w] {
			return false
		}
	}
	return true
}

func nameWords(s string) []string {
	var out []string
	for _, w := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) }) {
		if len([]rune(w)) >= 3 {
			out = append(out, w)
		}
	}
	return out
}

var (
	phoneLike = regexp.MustCompile(`(?:\+?91[\s-]?)?[6-9]\d{4}[\s-]?\d{5}`)
	emailLike = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`)
)

func planDescription(p *planRow, r rowView) {
	d := r.get("Description")
	if strings.TrimFunc(d, func(r rune) bool { return unicode.IsPunct(r) || unicode.IsSpace(r) }) == "" {
		if d != "" {
			p.flag("Description is just %q: left empty", d)
		}
		return
	}
	if phoneLike.MatchString(d) || emailLike.MatchString(d) {
		p.flag("DESCRIPTION CONTAINS A PHONE NUMBER OR EMAIL and descriptions are public")
	}
	p.Description = d
}

// --- location, areas, height, category ---

var mapsQ = regexp.MustCompile(`[?&](?:q|destination)=(-?\d+(?:\.\d+)?),\s*(-?\d+(?:\.\d+)?)`)

func planLocation(p *planRow, r rowView) {
	latS, lngS, src := r.get("Latitude"), r.get("Longitude"), "Latitude/Longitude"
	if latS == "" || lngS == "" {
		for _, c := range []string{"Google Maps Link", "Google Maps Directions Link"} {
			if m := mapsQ.FindStringSubmatch(r.get(c)); m != nil {
				latS, lngS, src = m[1], m[2], c
				break
			}
		}
	}
	if latS == "" && lngS == "" {
		return
	}
	lat, err1 := strconv.ParseFloat(latS, 64)
	lng, err2 := strconv.ParseFloat(lngS, 64)
	if err1 != nil || err2 != nil || lat < -90 || lat > 90 || lng < -180 || lng > 180 || (lat == 0 && lng == 0) {
		p.flag("coordinates %q, %q are not valid: map pin left empty", latS, lngS)
		return
	}
	if lat < 6 || lat > 37.5 || lng < 68 || lng > 97.5 {
		p.flag("map pin %.5f, %.5f is outside India: check it", lat, lng)
	}
	if src != "Latitude/Longitude" {
		p.flag("map pin taken from %s", src)
	}
	p.Location = &models.Location{Lat: lat, Lng: lng, Source: domain.LocationManual}
}

// num parses a CSV number ("20,000" ok). ok is false for blank or text.
func num(s string) (float64, bool) {
	s = strings.ReplaceAll(strings.TrimSpace(s), ",", "")
	if s == "" {
		return 0, false
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

func area(v float64, unit string) *models.Area {
	sqm, _ := domain.ToCanonical(domain.DimArea, v, unit)
	return &models.Area{Value: v, Unit: unit, Sqm: sqm}
}

func planAreas(p *planRow, r rowView) {
	totFt, okTF := num(r.get("Total Area (SqFt)"))
	totM, okTM := num(r.get("Total Area (SqM)"))
	switch {
	case okTF && totFt > 0:
		p.TotalArea = area(totFt, domain.UnitSqft)
	case okTM && totM > 0:
		p.TotalArea = area(totM, domain.UnitSqm)
	}
	if okTF && totFt < 0 || okTM && totM < 0 {
		p.flag("negative total area: left empty")
	}
	if p.TotalArea == nil && ((okTF && totFt == 0) || (okTM && totM == 0)) {
		p.flag("total area is 0: left empty")
	}

	avFt, okAF := num(r.get("Available Area (SqFt)"))
	avM, okAM := num(r.get("Available Area (SqM)"))
	capType := strings.ToLower(r.get("Capacity Type"))
	switch {
	case okAF && avFt > 0 && okAM && avM > 0:
		if capType == "sq_m" {
			p.AvailableArea = area(avM, domain.UnitSqm)
		} else {
			p.AvailableArea = area(avFt, domain.UnitSqft)
		}
		p.flag("available area given as both %g sq ft and %g sq m: used %g %s (Capacity Type %q)",
			avFt, avM, p.AvailableArea.Value, p.AvailableArea.Unit, r.get("Capacity Type"))
	case okAF && avFt > 0:
		p.AvailableArea = area(avFt, domain.UnitSqft)
	case okAM && avM > 0:
		p.AvailableArea = area(avM, domain.UnitSqm)
	}
	if p.TotalArea != nil && p.AvailableArea != nil && p.AvailableArea.Sqm > p.TotalArea.Sqm*1.0001 {
		p.flag("available area (%g %s) is more than total area (%g %s)", p.AvailableArea.Value, p.AvailableArea.Unit, p.TotalArea.Value, p.TotalArea.Unit)
	}

	// Capacity not measured in floor area: staff note only.
	capV := r.get("Capacity Value")
	switch capType {
	case "", "sq_ft", "sq_m":
		if v, ok := num(capV); ok && v > 0 && (p.AvailableArea == nil || math.Abs(v-p.AvailableArea.Value) > 0.5) {
			p.note("Capacity (from sheet): %s %s", capV, r.get("Capacity Type"))
		}
	default:
		if capV != "" && capV != "0" {
			p.note("Capacity (from sheet): %s %s", capV, r.get("Capacity Type"))
		}
	}
	for _, c := range []string{"Total Containers", "Available Containers", "Pallet Capacity"} {
		if v, ok := num(r.get(c)); ok && v > 0 {
			p.note("%s: %s", c, r.get(c))
		}
	}
}

func planHeight(p *planRow, r rowView) {
	s := r.get("Ceiling Height")
	if s == "" {
		return
	}
	v, ok := num(s)
	switch {
	case !ok:
		p.flag("Ceiling Height %q is not a number: left empty", s)
		p.note("Ceiling height (from sheet): %s", s)
	case v == 0:
		p.flag("Ceiling Height is 0: left empty")
	case v < 0:
		p.flag("Ceiling Height %q is negative: left empty", s)
	default:
		if v < 10 || v > 60 {
			p.flag("ceiling height %g ft looks unusual: check it", v)
		}
		p.HeightFt = &v
	}
}

func planCategory(p *planRow, r rowView) {
	cat := r.get("Category")
	lc := strings.ToLower(cat)
	switch {
	case lc == "":
	case strings.HasPrefix(lc, "bonded"):
		p.Type = "bonded"
	case strings.HasPrefix(lc, "ftwz"):
		p.Type = "ftwz"
	case strings.HasPrefix(lc, "general"):
		p.Type = "general"
	}
	if cat != "" && !strings.EqualFold(cat, "bonded") && !strings.EqualFold(cat, "general") && !strings.EqualFold(cat, "ftwz") {
		p.note("Category (from sheet): %s", cat)
	}
	if strings.Contains(lc, "cold") || strings.Contains(strings.ToLower(r.get("Warehouse Category")), "cold") {
		p.ColdStorage = true
	}
	if t := r.get("Temperature Range"); t != "" {
		if p.ColdStorage {
			p.Temperature = t
		} else {
			p.note("Temperature range (from sheet): %s", t)
		}
	}
}

// --- rent ---

// planRent applies the owner's rent rules: keep the original unit and
// period (no conversion), per-sq-ft without a period = per month, blank or
// ₹0 = empty, anything unclear = staff note only.
func planRent(p *planRow, r rowView) {
	disp := r.get("Rent / Commercials (Display)")
	rate, okRate := num(r.get("Rate (Rs/SqFt)"))
	sqmWk, okSqmWk := num(r.get("Rent Per SqM Week (Rs)"))
	contWk, okContWk := num(r.get("Rent Per Container Week (Rs)"))
	period, unit := strings.ToLower(r.get("Rent Period")), strings.ToLower(r.get("Rent Unit"))
	orig := r.get("Price (original)")
	ndisp := strings.ToLower(strings.ReplaceAll(disp, " ", ""))

	set := func(amount float64, basis, text string) {
		p.Rent = &models.Money{Amount: int64(math.Round(amount * 100)), Currency: "INR", Basis: basis}
		p.RentText = text
	}
	unclear := func(why string) {
		p.RentUnclear = why
		p.RentText = "EMPTY (unclear, staff note)"
		p.note("Rent (unclear, not shown on the site): %s", why)
	}
	switch {
	case okContWk && contWk > 0:
		if ndisp != "" && !strings.Contains(ndisp, "/cont") {
			unclear(fmt.Sprintf("Rent Per Container Week %g but the sheet shows %q", contWk, disp))
			return
		}
		set(contWk, domain.BasisPerContainerWeek, fmt.Sprintf("₹%g per container per week", contWk))
	case okSqmWk && sqmWk > 0:
		if ndisp != "" && !strings.Contains(ndisp, "/sqm/wk") {
			unclear(fmt.Sprintf("Rent Per SqM Week %g but the sheet shows %q", sqmWk, disp))
			return
		}
		set(sqmWk, domain.BasisPerSqmWeek, fmt.Sprintf("₹%g per sq m per week", sqmWk))
	case okRate && rate > 0:
		want := fmt.Sprintf("₹%s/sqft", strconv.FormatFloat(rate, 'f', -1, 64))
		switch {
		case period == "day" && (ndisp == "" || ndisp == want+"/day"):
			set(rate, domain.BasisPerSqftDay, fmt.Sprintf("₹%g per sq ft per day", rate))
		case period == "" && unit == "" && (ndisp == "" || ndisp == want):
			set(rate, domain.BasisPerSqftMonth, fmt.Sprintf("₹%g per sq ft per month (no period given)", rate))
		default:
			why := fmt.Sprintf("Rate (Rs/SqFt) is %g", rate)
			if disp != "" {
				why += fmt.Sprintf(" but the sheet shows %q", disp)
			}
			if period != "" || unit != "" {
				why += fmt.Sprintf(" (Rent Period %q, Rent Unit %q)", period, unit)
			}
			unclear(why)
			return
		}
	default:
		p.RentText = "EMPTY (blank)"
		if (okRate && rate == 0) || strings.HasPrefix(ndisp, "₹0") {
			p.RentText = "EMPTY (₹0)"
		}
	}
	if orig != "" {
		if p.Rent == nil {
			unclear(fmt.Sprintf("Price (original) %s with no unit or period", orig))
		} else {
			p.note("Price (original) in sheet: %s", orig)
		}
	}
}

// fitTree checks each optional value against the target's field rules
// (validations such as a minimum) before the plan is hashed. A value the
// site would refuse is not stored: it is kept as a staff note and flagged.
func fitTree(snap *domain.Snapshot, plan []planRow) {
	root, ok := snap.Node(domain.RootKey)
	if !ok {
		return
	}
	for i := range plan {
		p := &plan[i]
		if p.HeightFt == nil {
			continue
		}
		f, ok := root.Field("height")
		if !ok {
			p.note("Ceiling height (from sheet): %g ft", *p.HeightFt)
			p.flag("the site has no height field: ceiling height %g ft kept as a staff note", *p.HeightFt)
			p.HeightFt = nil
			continue
		}
		v := &models.FieldValue{V: *p.HeightFt, Raw: &models.RawValue{Value: *p.HeightFt, Unit: domain.UnitFt}}
		if _, err := domain.CanonicalizeValue(f, v); err != nil {
			p.note("Ceiling height (from sheet): %g ft", *p.HeightFt)
			p.flag("HEIGHT NOT STORED: %g ft breaks the site's height rule (%v): kept as a staff note", *p.HeightFt, err)
			p.HeightFt = nil
		}
	}
}
