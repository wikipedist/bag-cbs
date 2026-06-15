package main

import (
	"cmp"
	"encoding/csv"
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"bag/util"
)

const (
	outputDir     = "output"
	spikeRatioMax = 4.0
	spikeRatioMin = 1.0 / spikeRatioMax // 0.25
)

type yearData struct {
	settlementNames   map[int]string
	summaryResidents  map[int]int
	postcodeResidents map[int]int
	cbsResidents      map[int]int
	postcodeCodes     map[int]map[string]struct{}
	cbsCodes          map[int]map[string]struct{}
	decision          map[int]string
}

// yearWindow holds three consecutive year values for one settlement.
type yearWindow[T any] struct {
	previousYear, currentYear, nextYear int
	previous, current, next             T
}

// --- Helpers ---

func fmtInt(n int) string {
	if n < 0 {
		return "-" + fmtInt(-n)
	}
	str := strconv.Itoa(n)
	out := make([]byte, 0, len(str)+len(str)/3)
	for i, c := range str {
		if i > 0 && (len(str)-i)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, byte(c))
	}
	return string(out)
}

func fmtCodeChanges(added, removed []string) string {
	const maxPreview = 5
	var parts []string
	if len(added) > 0 {
		preview := added
		suffix := ""
		if len(preview) > maxPreview {
			preview = preview[:maxPreview]
			suffix = "..."
		}
		parts = append(parts, fmt.Sprintf("+%d(%s%s)", len(added), strings.Join(preview, " "), suffix))
	}
	if len(removed) > 0 {
		preview := removed
		suffix := ""
		if len(preview) > maxPreview {
			preview = preview[:maxPreview]
			suffix = "..."
		}
		parts = append(parts, fmt.Sprintf("-%d(%s%s)", len(removed), strings.Join(preview, " "), suffix))
	}
	return strings.Join(parts, " ")
}

func setDiff(a, b map[string]struct{}) []string {
	var result []string
	for key := range a {
		if _, ok := b[key]; !ok {
			result = append(result, key)
		}
	}
	slices.Sort(result)
	return result
}

func parseCodeSet(s string) map[string]struct{} {
	codes := make(map[string]struct{})
	for code := range strings.FieldsSeq(s) {
		codes[code] = struct{}{}
	}
	return codes
}

func scanYears(dir string) []int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Cannot read output/:", err)
		os.Exit(1)
	}
	var years []int
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, "cbs_bag_") || !strings.HasSuffix(name, "_summary.csv") {
			continue
		}
		inner := strings.TrimSuffix(strings.TrimPrefix(name, "cbs_bag_"), "_summary.csv")
		if year, err := strconv.Atoi(inner); err == nil {
			years = append(years, year)
		}
	}
	slices.Sort(years)
	return years
}

// --- Generic data utilities ---

// loadSettlementCSV reads a CSV with settlement_id and a named value column,
// skipping rows where settlement_id is not a valid integer (e.g. UNKNOWN, TOTAL).
func loadSettlementCSV[T any](path, valueColumn string, parse func(string) T) map[int]T {
	file, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer file.Close()
	csvReader := csv.NewReader(file)
	header, err := csvReader.Read()
	if err != nil {
		return nil
	}
	idCol := util.ColIndex(header, "settlement_id")
	valueCol := util.ColIndex(header, valueColumn)
	if idCol < 0 || valueCol < 0 {
		return nil
	}
	result := make(map[int]T)
	for {
		row, err := csvReader.Read()
		if err != nil {
			break
		}
		if idCol >= len(row) || valueCol >= len(row) {
			continue
		}
		settlementID, err := strconv.Atoi(row[idCol])
		if err != nil {
			continue
		}
		result[settlementID] = parse(row[valueCol])
	}
	return result
}

func loadSettlementIntCSV(path, valueColumn string) map[int]int {
	return loadSettlementCSV(path, valueColumn, func(s string) int {
		if s == "" {
			return 0
		}
		n, _ := strconv.Atoi(s)
		return n
	})
}

// yearWindows returns all consecutive (previous, current, next) windows for which
// the settlement has data in all three years.
func yearWindows[T any](settlementID int, dataByYear map[int]map[int]T, years []int) []yearWindow[T] {
	var result []yearWindow[T]
	for i := 1; i < len(years)-1; i++ {
		previousMap, currentMap, nextMap := dataByYear[years[i-1]], dataByYear[years[i]], dataByYear[years[i+1]]
		if previousMap == nil || currentMap == nil || nextMap == nil {
			continue
		}
		previous, ok1 := previousMap[settlementID]
		current, ok2 := currentMap[settlementID]
		next, ok3 := nextMap[settlementID]
		if !ok1 || !ok2 || !ok3 {
			continue
		}
		result = append(result, yearWindow[T]{years[i-1], years[i], years[i+1], previous, current, next})
	}
	return result
}

func settlementValuesByYear(data map[int]*yearData, years []int, field func(*yearData) map[int]int) map[int]map[int]int {
	result := make(map[int]map[int]int, len(years))
	for _, year := range years {
		if d := data[year]; d != nil {
			result[year] = field(d)
		}
	}
	return result
}

// worstRatioPerSettlement keeps the issue with the most extreme ratio per settlement,
// then returns them sorted by ratio ascending.
func worstRatioPerSettlement[T any](issues []T, settlementID func(T) int, ratio func(T) float64) []T {
	worstBySettlement := make(map[int]T)
	for _, issue := range issues {
		id := settlementID(issue)
		existing, ok := worstBySettlement[id]
		if !ok || math.Abs(1-ratio(issue)) > math.Abs(1-ratio(existing)) {
			worstBySettlement[id] = issue
		}
	}
	deduped := make([]T, 0, len(worstBySettlement))
	for _, issue := range worstBySettlement {
		deduped = append(deduped, issue)
	}
	slices.SortFunc(deduped, func(a, b T) int { return cmp.Compare(ratio(a), ratio(b)) })
	return deduped
}

// --- Loaders ---

func loadSummary(year int, dir string) (names map[int]string, residents map[int]int) {
	path := filepath.Join(dir, fmt.Sprintf("cbs_bag_%d_summary.csv", year))
	file, err := os.Open(path)
	if err != nil {
		return nil, nil
	}
	defer file.Close()
	csvReader := csv.NewReader(file)
	header, err := csvReader.Read()
	if err != nil {
		return nil, nil
	}
	idCol := util.ColIndex(header, "settlement_id")
	nameCol := util.ColIndex(header, "name")
	residentsCol := util.ColIndex(header, "residents")
	names = make(map[int]string)
	residents = make(map[int]int)
	for {
		row, err := csvReader.Read()
		if err != nil {
			break
		}
		if idCol < 0 || idCol >= len(row) {
			continue
		}
		settlementID, err := strconv.Atoi(row[idCol])
		if err != nil {
			continue
		}
		if nameCol >= 0 && nameCol < len(row) {
			names[settlementID] = row[nameCol]
		}
		residentCount := 0
		if residentsCol >= 0 && residentsCol < len(row) && row[residentsCol] != "" {
			if count, err := strconv.Atoi(row[residentsCol]); err == nil {
				residentCount = count
			}
		}
		residents[settlementID] = residentCount
	}
	return names, residents
}

func loadPostcodeCodes(year int, dir string) map[int]map[string]struct{} {
	path := filepath.Join(dir, fmt.Sprintf("cbs_bag_%d_postcode_map_compact.csv", year))
	return loadSettlementCSV(path, "postcodes", parseCodeSet)
}

func loadCBSCodes(year int, dir string) map[int]map[string]struct{} {
	path := filepath.Join(dir, fmt.Sprintf("cbs_bag_%d_cbs_map_compact.csv", year))
	return loadSettlementCSV(path, "cbs_ids", parseCodeSet)
}

func loadDecisions(year int, dir string) map[int]string {
	path := filepath.Join(dir, fmt.Sprintf("cbs_bag_%d_decisions.csv", year))
	return loadSettlementCSV(path, "decision", func(s string) string { return s })
}

func loadYear(year int, dir string) *yearData {
	d := &yearData{}
	d.settlementNames, d.summaryResidents = loadSummary(year, dir)
	d.postcodeResidents = loadSettlementIntCSV(
		filepath.Join(dir, fmt.Sprintf("cbs_bag_%d_postcode_residents.csv", year)), "residents")
	d.cbsResidents = loadSettlementIntCSV(
		filepath.Join(dir, fmt.Sprintf("cbs_bag_%d_cbscode_residents.csv", year)), "residents")
	d.postcodeCodes = loadPostcodeCodes(year, dir)
	d.cbsCodes = loadCBSCodes(year, dir)
	d.decision = loadDecisions(year, dir)
	return d
}

func buildNameIndex(data map[int]*yearData, years []int) map[int]string {
	names := make(map[int]string)
	for _, year := range years {
		d := data[year]
		if d == nil {
			continue
		}
		for settlementID, name := range d.settlementNames {
			if _, ok := names[settlementID]; !ok && name != "" {
				names[settlementID] = name
			}
		}
	}
	return names
}

func collectSettlementIDs(data map[int]*yearData) []int {
	uniqueIDs := make(map[int]struct{})
	for _, d := range data {
		if d == nil {
			continue
		}
		for settlementID := range d.summaryResidents {
			uniqueIDs[settlementID] = struct{}{}
		}
		for settlementID := range d.postcodeResidents {
			uniqueIDs[settlementID] = struct{}{}
		}
		for settlementID := range d.cbsResidents {
			uniqueIDs[settlementID] = struct{}{}
		}
	}
	ids := make([]int, 0, len(uniqueIDs))
	for settlementID := range uniqueIDs {
		ids = append(ids, settlementID)
	}
	slices.Sort(ids)
	return ids
}

// --- Analysis sections ---

type residentSpikeIssue struct {
	settlementID      int
	name              string
	previousYear      int
	previousResidents int
	currentYear       int
	currentResidents  int
	nextYear          int
	nextResidents     int
	ratio             float64
}

func printResidentSpikes(residentsByYear map[int]map[int]int, settlementIDs []int, names map[int]string, years []int) {
	var issues []residentSpikeIssue
	for _, settlementID := range settlementIDs {
		for _, t := range yearWindows(settlementID, residentsByYear, years) {
			avgNeighbors := float64(t.previous+t.next) / 2
			if avgNeighbors < 50 {
				continue
			}
			ratio := float64(t.current) / avgNeighbors
			if ratio >= spikeRatioMin && ratio <= spikeRatioMax {
				continue
			}
			// Skip drops where current is close to previous: the low ratio is caused
			// by a spike in next year, not an actual drop from the previous year.
			if ratio < spikeRatioMin && (t.previous == 0 || float64(t.current) >= 0.5*float64(t.previous)) {
				continue
			}
			issues = append(issues, residentSpikeIssue{
				settlementID:      settlementID,
				name:              names[settlementID],
				previousYear:      t.previousYear,
				previousResidents: t.previous,
				currentYear:       t.currentYear,
				currentResidents:  t.current,
				nextYear:          t.nextYear,
				nextResidents:     t.next,
				ratio:             ratio,
			})
		}
	}

	deduped := worstRatioPerSettlement(issues,
		func(i residentSpikeIssue) int { return i.settlementID },
		func(i residentSpikeIssue) float64 { return i.ratio },
	)

	fmt.Printf("%-6s  %-35s  %-16s  %-16s  %-16s  %6s\n", "SID", "Name", "Prev", "Curr", "Next", "Ratio")
	fmt.Println(strings.Repeat("-", 105))
	for _, issue := range deduped {
		previous := fmt.Sprintf("%d: %s", issue.previousYear, fmtInt(issue.previousResidents))
		current := fmt.Sprintf("%d: %s", issue.currentYear, fmtInt(issue.currentResidents))
		next := fmt.Sprintf("%d: %s", issue.nextYear, fmtInt(issue.nextResidents))
		flag := " <-- SPIKE"
		if issue.ratio < spikeRatioMin {
			flag = " <-- DROP"
		}
		fmt.Printf("%6d  %-35s  %16s  %16s  %16s  %6.2f%s\n",
			issue.settlementID, issue.name, previous, current, next, issue.ratio, flag)
	}
	fmt.Printf("%d issues found.\n", len(deduped))
}

type churnIssue struct {
	settlementID  int
	name          string
	previousYear  int
	currentYear   int
	nextYear      int
	previousCount int
	currentCount  int
	nextCount     int
	ratio         float64
	added         []string
	removed       []string
}

func reportMappingChurn(title string, codesField func(*yearData) map[int]map[string]struct{}, footer string, years []int, data map[int]*yearData, settlementIDs []int, names map[int]string) {
	fmt.Printf("\n=== %s ===\n", title)

	codesByYear := make(map[int]map[int]map[string]struct{}, len(years))
	for _, year := range years {
		if d := data[year]; d != nil {
			codesByYear[year] = codesField(d)
		}
	}

	var issues []churnIssue
	for _, settlementID := range settlementIDs {
		for _, t := range yearWindows(settlementID, codesByYear, years) {
			previousCount, currentCount, nextCount := len(t.previous), len(t.current), len(t.next)
			avgCount := float64(previousCount+nextCount) / 2
			if avgCount == 0 {
				continue
			}
			ratio := float64(currentCount) / avgCount
			added := setDiff(t.current, t.previous)
			removed := setDiff(t.previous, t.current)
			countSpike := (ratio < spikeRatioMin || ratio > spikeRatioMax) && len(added)+len(removed) > 0
			churnThreshold := math.Max(3, math.Round(avgCount*0.5))
			hasChurn := float64(len(added)+len(removed)) >= churnThreshold
			if !countSpike && !hasChurn {
				continue
			}
			issues = append(issues, churnIssue{
				settlementID:  settlementID,
				name:          names[settlementID],
				previousYear:  t.previousYear,
				currentYear:   t.currentYear,
				nextYear:      t.nextYear,
				previousCount: previousCount,
				currentCount:  currentCount,
				nextCount:     nextCount,
				ratio:         ratio,
				added:         added,
				removed:       removed,
			})
		}
	}

	deduped := worstRatioPerSettlement(issues,
		func(i churnIssue) int { return i.settlementID },
		func(i churnIssue) float64 { return i.ratio },
	)

	fmt.Printf("%-6s  %-35s  %12s  %12s  %12s  %6s  %s\n", "SID", "Name", "Prev", "Curr", "Next", "Ratio", "Changes")
	fmt.Println(strings.Repeat("-", 110))
	for _, issue := range deduped {
		previous := fmt.Sprintf("%d: %d", issue.previousYear, issue.previousCount)
		current := fmt.Sprintf("%d: %d", issue.currentYear, issue.currentCount)
		next := fmt.Sprintf("%d: %d", issue.nextYear, issue.nextCount)
		fmt.Printf("%6d  %-35s  %12s  %12s  %12s  %6.2f  %s\n",
			issue.settlementID, issue.name, previous, current, next, issue.ratio,
			fmtCodeChanges(issue.added, issue.removed))
	}
	fmt.Printf("%d settlements with %s.\n", len(deduped), footer)
}

type decisionChurnIssue struct {
	settlementID int
	name         string
	sequence     []string
	flipCount    int
}

type divergenceIssue struct {
	year              int
	settlementID      int
	name              string
	postcodeResidents int
	cbsResidents      int
	ratio             float64
	decision          string
}

func reportSummaryResidentSpikes(years []int, data map[int]*yearData, settlementIDs []int, names map[int]string) {
	fmt.Println("=== Summary residents: year-over-year spikes ===")
	summaryByYear := settlementValuesByYear(data, years, func(d *yearData) map[int]int { return d.summaryResidents })
	printResidentSpikes(summaryByYear, settlementIDs, names, years)

	fmt.Println("\n--- Gaps (0 residents, neighbour year > 200) ---")
	gapCount := 0
	for _, settlementID := range settlementIDs {
		for _, t := range yearWindows(settlementID, summaryByYear, years) {
			if t.current == 0 && (t.previous > 200 || t.next > 200) {
				fmt.Printf("  %6d  %-35s  %d: %s  →  %d: 0  →  %d: %s\n",
					settlementID, names[settlementID],
					t.previousYear, fmtInt(t.previous),
					t.currentYear,
					t.nextYear, fmtInt(t.next))
				gapCount++
			}
		}
	}
	fmt.Printf("%d gap issues found.\n", gapCount)
}

func reportPreMergeResidentSpikes(years []int, data map[int]*yearData, settlementIDs []int, names map[int]string) {
	postcodeByYear := settlementValuesByYear(data, years, func(d *yearData) map[int]int { return d.postcodeResidents })
	cbsByYear := settlementValuesByYear(data, years, func(d *yearData) map[int]int { return d.cbsResidents })

	fmt.Println("\n=== Postcode-source residents: year-over-year spikes ===")
	printResidentSpikes(postcodeByYear, settlementIDs, names, years)

	fmt.Println("\n=== CBS-source residents: year-over-year spikes ===")
	printResidentSpikes(cbsByYear, settlementIDs, names, years)
}

func reportPostcodeMappingChurn(years []int, data map[int]*yearData, settlementIDs []int, names map[int]string) {
	reportMappingChurn("Postcode mapping churn",
		func(d *yearData) map[int]map[string]struct{} { return d.postcodeCodes },
		"postcode mapping changes",
		years, data, settlementIDs, names)
}

func reportCBSMappingChurn(years []int, data map[int]*yearData, settlementIDs []int, names map[int]string) {
	reportMappingChurn("CBS area mapping churn",
		func(d *yearData) map[int]map[string]struct{} { return d.cbsCodes },
		"CBS area mapping changes",
		years, data, settlementIDs, names)
}

func reportDecisionChurn(years []int, data map[int]*yearData, settlementIDs []int, names map[int]string) {
	fmt.Println("\n=== Source decision churn ===")

	var issues []decisionChurnIssue
	for _, settlementID := range settlementIDs {
		var sequence []string
		var decisions []string
		for _, year := range years {
			d := data[year]
			if d == nil {
				continue
			}
			dec, ok := d.decision[settlementID]
			if !ok {
				continue
			}
			short := "pc"
			if dec != "postcode" {
				short = dec
			}
			sequence = append(sequence, fmt.Sprintf("%d:%s", year, short))
			decisions = append(decisions, dec)
		}
		if len(decisions) < 2 {
			continue
		}
		flipCount := 0
		for i := 1; i < len(decisions); i++ {
			if decisions[i] != decisions[i-1] {
				flipCount++
			}
		}
		if flipCount == 0 {
			continue
		}
		issues = append(issues, decisionChurnIssue{
			settlementID: settlementID,
			name:         names[settlementID],
			sequence:     sequence,
			flipCount:    flipCount,
		})
	}

	slices.SortFunc(issues, func(a, b decisionChurnIssue) int {
		if a.flipCount != b.flipCount {
			return cmp.Compare(b.flipCount, a.flipCount)
		}
		return cmp.Compare(a.settlementID, b.settlementID)
	})

	fmt.Printf("%-6s  %-35s  %5s  %s\n", "SID", "Name", "Flips", "Decisions")
	fmt.Println(strings.Repeat("-", 90))
	for _, issue := range issues {
		fmt.Printf("%6d  %-35s  %5d  %s\n",
			issue.settlementID, issue.name, issue.flipCount, strings.Join(issue.sequence, "  "))
	}
	fmt.Printf("%d settlements with source decision changes.\n", len(issues))
}

func reportSourceDivergence(years []int, data map[int]*yearData, settlementIDs []int, names map[int]string) {
	fmt.Println("\n=== Source divergence: postcode vs CBS (ratio outside 0.5-2.0, CBS >= 100) ===")

	var issues []divergenceIssue
	for _, year := range years {
		d := data[year]
		if d == nil {
			continue
		}
		for _, settlementID := range settlementIDs {
			postcodeResidents, hasPostcode := d.postcodeResidents[settlementID]
			cbsResidents, hasCBS := d.cbsResidents[settlementID]
			if !hasPostcode || !hasCBS || cbsResidents < 100 || postcodeResidents == 0 {
				continue
			}
			ratio := float64(postcodeResidents) / float64(cbsResidents)
			if ratio >= 0.5 && ratio <= 2.0 {
				continue
			}
			issues = append(issues, divergenceIssue{
				year:              year,
				settlementID:      settlementID,
				name:              names[settlementID],
				postcodeResidents: postcodeResidents,
				cbsResidents:      cbsResidents,
				ratio:             ratio,
				decision:          d.decision[settlementID],
			})
		}
	}

	slices.SortFunc(issues, func(a, b divergenceIssue) int {
		return cmp.Compare(math.Abs(1-b.ratio), math.Abs(1-a.ratio))
	})

	fmt.Printf("%-6s  %-6s  %-35s  %8s  %8s  %7s  %s\n", "Year", "SID", "Name", "Postcode", "CBS", "PC/CBS", "Decision")
	fmt.Println(strings.Repeat("-", 88))
	for _, issue := range issues {
		fmt.Printf("%-6d  %6d  %-35s  %8s  %8s  %7.2f  %s\n",
			issue.year, issue.settlementID, issue.name,
			fmtInt(issue.postcodeResidents), fmtInt(issue.cbsResidents),
			issue.ratio, issue.decision)
	}
	fmt.Printf("%d total divergences.\n", len(issues))
}

type municipalityCheckRow struct {
	cbsResidents    int
	settlementSum   int
	settlementCount int
	diff            int
}

func loadMunicipalityCheck(year int, dir string) map[int]municipalityCheckRow {
	path := filepath.Join(dir, fmt.Sprintf("cbs_bag_%d_municipality_check.csv", year))
	file, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer file.Close()
	csvReader := csv.NewReader(file)
	header, err := csvReader.Read()
	if err != nil {
		return nil
	}
	idCol := util.ColIndex(header, "municipality_id")
	cbsCol := util.ColIndex(header, "cbs_residents")
	sumCol := util.ColIndex(header, "settlement_sum")
	countCol := util.ColIndex(header, "settlement_count")
	diffCol := util.ColIndex(header, "diff")
	if idCol < 0 {
		return nil
	}
	atoiCol := func(row []string, col int) int {
		if col < 0 || col >= len(row) {
			return 0
		}
		n, _ := strconv.Atoi(row[col])
		return n
	}
	result := make(map[int]municipalityCheckRow)
	for {
		row, err := csvReader.Read()
		if err != nil {
			break
		}
		if idCol >= len(row) {
			continue
		}
		id, err := strconv.Atoi(row[idCol])
		if err != nil {
			continue
		}
		result[id] = municipalityCheckRow{
			cbsResidents:    atoiCol(row, cbsCol),
			settlementSum:   atoiCol(row, sumCol),
			settlementCount: atoiCol(row, countCol),
			diff:            atoiCol(row, diffCol),
		}
	}
	return result
}

// reportMunicipalityCheckAnomalies surfaces five classes of issue that other
// settlement-level reports cannot see, because they only show up after aggregating
// settlement_sum by municipality and comparing to the official CBS municipality total.
//
//  1. NO_CBS_DATA — settlement_sum > 0 but CBS has nothing for that municipality
//     (e.g. CBS 2015 KWB had no row for the freshly-merged De Fryske Marren 1940).
//  2. DIFF_JUMP — |diff| was within noise last year and exceeds jumpThreshold this
//     year (annexation-timing mismatches between BAG GEM-WPL and CBS KWB).
//  3. CHRONIC — |diff| exceeds jumpThreshold in chronicMin consecutive years
//     (persistent boundary disagreements like Kerkrade/Eygelshoven).
//  4. DISAPPEARED — municipality present last year, absent this year (mostly
//     expected merger cycles; summarised per year rather than per municipality).
//  5. SOURCE_DROPOUT — postcode-decided settlements collapsed year-over-year,
//     meaning the comparison is now largely CBS-vs-CBS (circular) and CHRONIC
//     boundary issues will silently disappear from the report.
func reportMunicipalityCheckAnomalies(years []int, data map[int]*yearData, dir string) {
	fmt.Println("\n=== Municipality check anomalies ===")

	byYear := make(map[int]map[int]municipalityCheckRow)
	for _, y := range years {
		if d := loadMunicipalityCheck(y, dir); d != nil {
			byYear[y] = d
		}
	}
	if len(byYear) == 0 {
		fmt.Println("(no municipality_check files found)")
		return
	}

	allIDs := make(map[int]struct{})
	for _, d := range byYear {
		for id := range d {
			allIDs[id] = struct{}{}
		}
	}
	ids := make([]int, 0, len(allIDs))
	for id := range allIDs {
		ids = append(ids, id)
	}
	slices.Sort(ids)

	const (
		noiseFloor    = 50
		jumpThreshold = 1000
		chronicMin    = 3
	)
	absInt := func(x int) int {
		if x < 0 {
			return -x
		}
		return x
	}

	type finding struct {
		firstYear, lastYear int
		municipalityID      int
		kind                string
		details             string
	}
	var findings []finding
	disappearedByYear := make(map[int][]int) // year → municipality IDs that vanished entering that year

	// SOURCE_DROPOUT: count decisions per year, flag halving year-over-year for either
	// source. When postcode-decided settlements collapse, our_sum reduces to summing CBS
	// area data — i.e. the very data CBS itself reports per municipality — so |diff|
	// trivially shrinks and CHRONIC findings for that year are unreliable. The same
	// applies if CBS area decisions evaporate (unlikely but symmetric).
	const (
		dropoutMinPrev = 100  // need at least this many in the prior year to be meaningful
		dropoutRatio   = 0.5  // halved or worse counts as dropout
	)
	countDecisions := func(d *yearData) (pc, cbs int) {
		if d == nil {
			return 0, 0
		}
		for _, dec := range d.decision {
			switch dec {
			case "postcode":
				pc++
			case "cbs":
				cbs++
			}
		}
		return pc, cbs
	}
	for i := 1; i < len(years); i++ {
		prevPC, prevCBS := countDecisions(data[years[i-1]])
		currPC, currCBS := countDecisions(data[years[i]])
		if prevPC >= dropoutMinPrev && float64(currPC) < float64(prevPC)*dropoutRatio {
			findings = append(findings, finding{
				firstYear: years[i], municipalityID: -1, kind: "SOURCE_DROPOUT",
				details: fmt.Sprintf("postcode-decided settlements %d → %d (comparison is now largely CBS↔CBS — CHRONIC findings this year are suspect)",
					prevPC, currPC),
			})
		}
		if prevCBS >= dropoutMinPrev && float64(currCBS) < float64(prevCBS)*dropoutRatio {
			findings = append(findings, finding{
				firstYear: years[i], municipalityID: -1, kind: "SOURCE_DROPOUT",
				details: fmt.Sprintf("CBS-decided settlements %d → %d", prevCBS, currCBS),
			})
		}
	}

	for _, id := range ids {
		var prev *municipalityCheckRow
		var prevYear int
		chronicCount := 0
		chronicStart := 0
		chronicWorst := 0
		flushChronic := func() {
			if chronicCount >= chronicMin {
				findings = append(findings, finding{
					firstYear: chronicStart, lastYear: prevYear,
					municipalityID: id, kind: "CHRONIC",
					details: fmt.Sprintf("|diff|>%d in %d consecutive years (worst %d)",
						jumpThreshold, chronicCount, chronicWorst),
				})
			}
			chronicCount, chronicWorst = 0, 0
		}

		for _, y := range years {
			row, ok := byYear[y][id]
			if !ok {
				if prev != nil && byYear[y] != nil {
					disappearedByYear[y] = append(disappearedByYear[y], id)
				}
				flushChronic()
				prev = nil
				continue
			}
			if row.cbsResidents == 0 && row.settlementSum > 100 {
				findings = append(findings, finding{
					firstYear: y, municipalityID: id, kind: "NO_CBS_DATA",
					details: fmt.Sprintf("settlement_sum=%d but cbs_residents=0", row.settlementSum),
				})
			}
			if prev != nil {
				absPrev := absInt(prev.diff)
				absCurr := absInt(row.diff)
				if absPrev < noiseFloor && absCurr-absPrev > jumpThreshold {
					findings = append(findings, finding{
						firstYear: y, municipalityID: id, kind: "DIFF_JUMP",
						details: fmt.Sprintf("|diff| %d → %d between %d and %d",
							absPrev, absCurr, prevYear, y),
					})
				}
			}
			if absInt(row.diff) > jumpThreshold {
				if chronicCount == 0 {
					chronicStart = y
				}
				chronicCount++
				if absInt(row.diff) > chronicWorst {
					chronicWorst = absInt(row.diff)
				}
			} else {
				flushChronic()
			}
			prev = &row
			prevYear = y
		}
		flushChronic()
	}

	// Aggregate DISAPPEARED into one summary line per year.
	for y, vanished := range disappearedByYear {
		slices.Sort(vanished)
		preview := vanished
		suffix := ""
		if len(preview) > 6 {
			preview = preview[:6]
			suffix = " …"
		}
		strs := make([]string, len(preview))
		for i, id := range preview {
			strs[i] = fmt.Sprintf("%04d", id)
		}
		findings = append(findings, finding{
			firstYear: y, municipalityID: -1, kind: "DISAPPEARED",
			details: fmt.Sprintf("%d municipalities vanished entering %d (%s%s)",
				len(vanished), y, strings.Join(strs, ", "), suffix),
		})
	}

	if len(findings) == 0 {
		fmt.Println("No anomalies.")
		return
	}

	slices.SortFunc(findings, func(a, b finding) int {
		if a.firstYear != b.firstYear {
			return cmp.Compare(a.firstYear, b.firstYear)
		}
		return cmp.Compare(a.municipalityID, b.municipalityID)
	})

	fmt.Printf("%-9s  %-5s  %-12s  %s\n", "Years", "Muni", "Kind", "Details")
	fmt.Println(strings.Repeat("-", 100))
	for _, f := range findings {
		yearStr := strconv.Itoa(f.firstYear)
		if f.lastYear > 0 && f.lastYear != f.firstYear {
			yearStr = fmt.Sprintf("%d-%d", f.firstYear, f.lastYear)
		}
		muniStr := "—"
		if f.municipalityID >= 0 {
			muniStr = fmt.Sprintf("%04d", f.municipalityID)
		}
		fmt.Printf("%-9s  %-5s  %-12s  %s\n", yearStr, muniStr, f.kind, f.details)
	}
	fmt.Printf("%d findings.\n", len(findings))
}

func main() {
	flag.Parse()
	years := scanYears(outputDir)
	if len(flag.Args()) > 0 {
		requested := util.ParseYears(flag.Args())
		requestedSet := make(map[int]struct{}, len(requested))
		for _, y := range requested {
			requestedSet[y] = struct{}{}
		}
		filtered := years[:0]
		for _, y := range years {
			if _, ok := requestedSet[y]; ok {
				filtered = append(filtered, y)
			}
		}
		years = filtered
	}
	if len(years) < 3 {
		fmt.Println("Need at least 3 output years to analyse.")
		return
	}

	data := make(map[int]*yearData, len(years))
	for _, year := range years {
		data[year] = loadYear(year, outputDir)
	}

	names := buildNameIndex(data, years)
	settlementIDs := collectSettlementIDs(data)

	reportSummaryResidentSpikes(years, data, settlementIDs, names)
	reportPreMergeResidentSpikes(years, data, settlementIDs, names)
	reportPostcodeMappingChurn(years, data, settlementIDs, names)
	reportCBSMappingChurn(years, data, settlementIDs, names)
	reportDecisionChurn(years, data, settlementIDs, names)
	reportSourceDivergence(years, data, settlementIDs, names)
	reportMunicipalityCheckAnomalies(years, data, outputDir)
}
