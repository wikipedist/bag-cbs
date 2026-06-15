package main

import (
	"cmp"
	"encoding/csv"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"

	"bag/bagextract"
	"bag/cbsextract"
	"bag/util"
)

type cbsStepIDs struct {
	LoadingInput, BuildingTrees, WritingMaps, DecidingSources,
	LoadingCBSResidentData, ComputingResidents, WritingOutput, Done util.Step
}

var cbsSteps, cbsStepLabels = util.DefineSteps(func(next func(string) util.Step) cbsStepIDs {
	return cbsStepIDs{
		LoadingInput:           next("Loading input files"),
		BuildingTrees:          next("Building trees"),
		WritingMaps:            next("Writing maps"),
		DecidingSources:        next("Deciding sources"),
		LoadingCBSResidentData: next("Loading CBS resident data"),
		ComputingResidents:     next("Computing residents"),
		WritingOutput:          next("Writing output"),
		Done:                   next(""),
	}
})

// --- Helpers ---

func writeCSV(path string, fn func(w *csv.Writer)) {
	if err := util.WriteCSV(path, fn); err != nil {
		fmt.Fprintln(os.Stderr, "Error writing", path, err)
	}
}

func joinSortedCodes(codes map[util.TrieKey]struct{}) string {
	strs := make([]string, 0, len(codes))
	for code := range codes {
		strs = append(strs, code.String())
	}
	slices.Sort(strs)
	return strings.Join(strs, " ")
}

func formatAddrCounts(addrCounts map[bagextract.SettlementID]int, settlements bagextract.SettlementInfoMap) string {
	type entry struct {
		settlementID bagextract.SettlementID
		count        int
	}
	entries := make([]entry, 0, len(addrCounts))
	total := 0
	for settlementID, addrCount := range addrCounts {
		entries = append(entries, entry{settlementID, addrCount})
		total += addrCount
	}
	slices.SortFunc(entries, func(a, b entry) int {
		if c := cmp.Compare(b.count, a.count); c != 0 {
			return c
		}
		return cmp.Compare(a.settlementID, b.settlementID)
	})
	parts := make([]string, len(entries))
	for i, e := range entries {
		name := "unknown"
		if settlementInfo, ok := settlements[e.settlementID]; ok {
			name = settlementInfo.Name
		}
		parts[i] = fmt.Sprintf("%d:%s=%d(%.2f)", e.settlementID, name, e.count, float64(e.count)/float64(total))
	}
	return strings.Join(parts, ";")
}

func sortedSettlementIDs(settlements bagextract.SettlementInfoMap, codeMap map[bagextract.SettlementID]map[util.TrieKey]struct{}) []bagextract.SettlementID {
	all := make(map[bagextract.SettlementID]struct{}, len(settlements)+len(codeMap))
	for settlementID := range settlements {
		all[settlementID] = struct{}{}
	}
	for settlementID := range codeMap {
		all[settlementID] = struct{}{}
	}
	settlementIDs := make([]bagextract.SettlementID, 0, len(all))
	for settlementID := range all {
		settlementIDs = append(settlementIDs, settlementID)
	}
	slices.Sort(settlementIDs)
	return settlementIDs
}

// --- Config readers ---

// ExclusionSet maps a settlement ID to the data source that should be excluded
// for that settlement in a specific year, as configured in cbs_overrides.csv.
type ExclusionSet map[bagextract.SettlementID]cbsextract.CBSDataType

func loadExclusions(path string) (map[int]ExclusionSet, error) {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()

	csvReader := csv.NewReader(f)
	_, _ = csvReader.Read()
	result := make(map[int]ExclusionSet)
	for {
		row, err := csvReader.Read()
		if err != nil {
			break
		}
		if len(row) < 3 {
			continue
		}
		year, err := strconv.Atoi(strings.TrimSpace(row[0]))
		if err != nil {
			continue
		}
		settlementID, err := strconv.Atoi(strings.TrimSpace(row[1]))
		if err != nil {
			continue
		}
		excludedSource, ok := cbsextract.ParseCBSDataType(strings.TrimSpace(row[2]))
		if !ok {
			continue
		}
		if result[year] == nil {
			result[year] = make(ExclusionSet)
		}
		result[year][bagextract.SettlementID(settlementID)] = excludedSource
	}
	return result, nil
}

// readSettlementRemap reads bag_settlement_splits.json and returns alias→primary ID map.
func readSettlementRemap(path string) (map[bagextract.SettlementID]bagextract.SettlementID, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Settlements []struct {
			Primary string   `json:"primary"`
			Aliases []string `json:"aliases"`
		} `json:"woonplaatsen"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		return nil, err
	}
	result := make(map[bagextract.SettlementID]bagextract.SettlementID)
	for _, entry := range parsed.Settlements {
		primaryInt, err := strconv.Atoi(entry.Primary)
		if err != nil {
			return nil, fmt.Errorf("invalid primary settlement ID %q: %w", entry.Primary, err)
		}
		primaryID := bagextract.SettlementID(primaryInt)
		for _, alias := range entry.Aliases {
			aliasInt, err := strconv.Atoi(alias)
			if err != nil {
				return nil, fmt.Errorf("invalid alias settlement ID %q: %w", alias, err)
			}
			result[bagextract.SettlementID(aliasInt)] = primaryID
		}
	}
	return result, nil
}

type optionalFile struct {
	path    string
	feature string // human-readable description of what the file enables
}

func checkYearPrerequisites(year int, config cbsextract.Config, outputDir string) (critical []string, optional []optionalFile) {
	for _, path := range []string{
		filepath.Join(outputDir, fmt.Sprintf("bag_%d_08_postcode6_settlement_address_map.csv", year)),
		filepath.Join(outputDir, fmt.Sprintf("bag_%d_08_settlements.csv", year)),
	} {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			critical = append(critical, path)
		}
	}

	if addressFile, ok := config.AddressFiles[year]; ok {
		path := filepath.Join("input/cbs/postcode-huisnummer-cbs", addressFile.File)
		if _, err := os.Stat(path); os.IsNotExist(err) {
			optional = append(optional, optionalFile{path, "CBS-code mapping and address filtering"})
		}
	} else {
		optional = append(optional, optionalFile{
			fmt.Sprintf("address_files[%d]", year),
			"CBS-code mapping and address filtering",
		})
	}

	dataset := config.PostcodeDatasets[year]
	for _, postcodeDataset := range []cbsextract.PostcodeNDataset{dataset.PC4, dataset.PC5, dataset.PC6} {
		if postcodeDataset.File == "" {
			continue
		}
		path := filepath.Join("input/cbs/kerncijfers-postcode", postcodeDataset.File)
		if _, err := os.Stat(path); os.IsNotExist(err) {
			optional = append(optional, optionalFile{path, "postcode-based residents"})
		}
	}

	areaStatsDir := "input/cbs/kerncijfers-cbs-wijk-buurt"
	if file, ok := config.AreaStatsFiles[year]; ok {
		path := filepath.Join(areaStatsDir, file)
		if _, err := os.Stat(path); os.IsNotExist(err) {
			optional = append(optional, optionalFile{path, "CBS-code residents"})
		}
	} else {
		base := filepath.Join(areaStatsDir, fmt.Sprintf("kwb-%d", year))
		found := false
		for _, ext := range []string{".xlsx", ".xls"} {
			if _, err := os.Stat(base + ext); err == nil {
				found = true
				break
			}
		}
		if !found {
			optional = append(optional, optionalFile{base + "[.xlsx/.xls]", "CBS-code residents"})
		}
	}
	return
}

// --- Code map computation ---

// findUnmappedRoots returns root-level codes in the tree not covered by any settlement.
// A root is covered if any settlement holds a code at depth 0 or whose Level(0) equals the root
// (handles the case where compression promotes sub-codes to the root after assignment).
func findUnmappedRoots(tree map[util.TrieKey]*AddrNode, codeMap map[bagextract.SettlementID]map[util.TrieKey]struct{}) map[util.TrieKey]struct{} {
	covered := make(map[util.TrieKey]struct{})
	for _, codes := range codeMap {
		for code := range codes {
			covered[code.Level(0)] = struct{}{}
		}
	}
	unmapped := make(map[util.TrieKey]struct{})
	for root := range tree {
		if _, ok := covered[root]; !ok {
			unmapped[root] = struct{}{}
		}
	}
	return unmapped
}

func computeAddressStats(
	codeMap map[bagextract.SettlementID]map[util.TrieKey]struct{},
	tree map[util.TrieKey]*AddrNode,
) (matchPct map[bagextract.SettlementID]float64, totals map[bagextract.SettlementID]int) {
	matchPct = make(map[bagextract.SettlementID]float64, len(codeMap))
	totals = make(map[bagextract.SettlementID]int, len(codeMap))
	for settlementID, codes := range codeMap {
		matchPct[settlementID], totals[settlementID] = ComputeMatchStats(codes, tree, settlementID)
	}
	return
}

// --- Writers ---

func writeSettlementCodeMapCSV(
	codeMap map[bagextract.SettlementID]map[util.TrieKey]struct{},
	exclusionMap map[bagextract.SettlementID]map[util.TrieKey]struct{},
	unmappedCodes map[util.TrieKey]struct{},
	settlements bagextract.SettlementInfoMap,
	path, codeColumn string,
) {
	writeCSV(path, func(w *csv.Writer) {
		_ = w.Write([]string{
			"settlement_id",
			codeColumn + "_count",
			"excluded_" + codeColumn + "_count",
			codeColumn + "s",
			"excluded_" + codeColumn + "s",
		})
		for _, settlementID := range sortedSettlementIDs(settlements, codeMap) {
			codes := codeMap[settlementID]
			excluded := exclusionMap[settlementID]
			_ = w.Write([]string{
				strconv.Itoa(int(settlementID)),
				strconv.Itoa(len(codes)),
				strconv.Itoa(len(excluded)),
				joinSortedCodes(codes),
				joinSortedCodes(excluded),
			})
		}
		_ = w.Write([]string{"UNKNOWN", strconv.Itoa(len(unmappedCodes)), "0", joinSortedCodes(unmappedCodes), ""})
	})
}

func writeRawCodeMapCSV(
	codeMap map[bagextract.SettlementID]map[util.TrieKey]struct{},
	unmappedCodes map[util.TrieKey]struct{},
	settlements bagextract.SettlementInfoMap,
	path, codeColumn string,
) {
	writeCSV(path, func(w *csv.Writer) {
		_ = w.Write([]string{
			"settlement_id",
			codeColumn + "_count",
			codeColumn + "s",
		})
		for _, settlementID := range sortedSettlementIDs(settlements, codeMap) {
			codes := codeMap[settlementID]
			_ = w.Write([]string{
				strconv.Itoa(int(settlementID)),
				strconv.Itoa(len(codes)),
				joinSortedCodes(codes),
			})
		}
		_ = w.Write([]string{"UNKNOWN", strconv.Itoa(len(unmappedCodes)), joinSortedCodes(unmappedCodes)})
	})
}

func writeDecisionsCSV(
	conflicts map[util.TrieKey]ConflictInfo,
	settlements bagextract.SettlementInfoMap,
	path string,
) {
	codes := make([]util.TrieKey, 0, len(conflicts))
	for code := range conflicts {
		codes = append(codes, code)
	}
	slices.SortFunc(codes, func(a, b util.TrieKey) int { return cmp.Compare(a.String(), b.String()) })
	writeCSV(path, func(w *csv.Writer) {
		_ = w.Write([]string{"code", "settlements", "parent_settlements", "resolution"})
		for _, code := range codes {
			info := conflicts[code]
			settlementsStr := formatAddrCounts(info.AddressCounts, settlements)
			parentStr := ""
			if len(info.ContextAddresses) > 0 {
				parentStr = formatAddrCounts(info.ContextAddresses, settlements)
			}
			var resolutionStr string
			if info.Winner != 0 {
				name := "unknown"
				if settlementInfo, ok := settlements[info.Winner]; ok {
					name = settlementInfo.Name
				}
				resolutionStr = fmt.Sprintf("%s:%d:%s", info.Resolution.String(), info.Winner, name)
			} else {
				resolutionStr = info.Resolution.String()
			}
			_ = w.Write([]string{code.String(), settlementsStr, parentStr, resolutionStr})
		}
	})
}

func writeResidentsCSV(residents map[bagextract.SettlementID]int, unmapped, rawTotal int, path string) {
	settlementIDs := make([]bagextract.SettlementID, 0, len(residents))
	mapped := 0
	for settlementID, residentCount := range residents {
		settlementIDs = append(settlementIDs, settlementID)
		mapped += residentCount
	}
	slices.Sort(settlementIDs)
	writeCSV(path, func(w *csv.Writer) {
		_ = w.Write([]string{"settlement_id", "residents"})
		for _, settlementID := range settlementIDs {
			_ = w.Write([]string{strconv.Itoa(int(settlementID)), strconv.Itoa(residents[settlementID])})
		}
		_ = w.Write([]string{"UNKNOWN", strconv.Itoa(unmapped)})
		_ = w.Write([]string{"TOTAL_MAPPED", strconv.Itoa(mapped)})
		_ = w.Write([]string{"TOTAL", strconv.Itoa(rawTotal)})
	})
}

// sourceStats holds the per-source (postcode or CBS) computed display values for one settlement row.
type sourceStats struct {
	count     string
	addresses string
	matchPct  string // empty if no codes assigned
}

func computeSourceStats(settlementID bagextract.SettlementID, source sourceData) sourceStats {
	count := len(source.codeMap[settlementID])
	if count == 0 {
		return sourceStats{count: "0", addresses: "0"}
	}
	matchStr := ""
	if matchPercent, ok := source.addressMatchPct[settlementID]; ok {
		matchStr = util.FmtFloat1(matchPercent)
	}
	return sourceStats{
		count:     strconv.Itoa(count),
		addresses: strconv.Itoa(source.addressTotal[settlementID]),
		matchPct:  matchStr,
	}
}

func writeSettlementDecisionsCSV(
	settlements bagextract.SettlementInfoMap,
	postcodeSource sourceData,
	cbsSource sourceData,
	decisionMap map[bagextract.SettlementID]cbsextract.CBSDataType,
	path string,
) {
	// A name collides when it appears in more than one municipality, or when any of
	// its settlements has no known municipality (so the name can't be disambiguated).
	municipalitiesByName := make(map[string]map[int32]struct{})
	nameCollisions := make(map[string]bool)
	for _, info := range settlements {
		if info.MunicipalityID == -1 {
			nameCollisions[info.Name] = true
			continue
		}
		if municipalitiesByName[info.Name] == nil {
			municipalitiesByName[info.Name] = make(map[int32]struct{})
		}
		municipalitiesByName[info.Name][info.MunicipalityID] = struct{}{}
	}
	for name, muns := range municipalitiesByName {
		if len(muns) > 1 {
			nameCollisions[name] = true
		}
	}

	writeCSV(path, func(w *csv.Writer) {
		_ = w.Write([]string{
			"settlement_id",
			"postcode_count", "postcode_addresses", "postcode_match%",
			"diff",
			"cbs_area_count", "cbs_area_addresses", "cbs_area_match%",
			"decision", "decided_match%",
			"name", "name_collision",
		})
		for _, settlementID := range sortedSettlementIDs(settlements, nil) {
			info := settlements[settlementID]
			decision := decisionMap[settlementID]
			postcodeStat := computeSourceStats(settlementID, postcodeSource)
			cbsStat := computeSourceStats(settlementID, cbsSource)

			addressDiff := postcodeSource.addressTotal[settlementID] - cbsSource.addressTotal[settlementID]
			if addressDiff < 0 {
				addressDiff = -addressDiff
			}

			decidedMatchStr := ""
			switch decision {
			case cbsextract.CBSDataPostcode:
				decidedMatchStr = postcodeStat.matchPct
			case cbsextract.CBSDataCBS:
				decidedMatchStr = cbsStat.matchPct
			}

			collisionStr := ""
			if nameCollisions[info.Name] {
				collisionStr = "1"
			}

			_ = w.Write([]string{
				strconv.Itoa(int(settlementID)),
				postcodeStat.count, postcodeStat.addresses, postcodeStat.matchPct,
				strconv.Itoa(addressDiff),
				cbsStat.count, cbsStat.addresses, cbsStat.matchPct,
				decision.String(), decidedMatchStr,
				info.Name, collisionStr,
			})
		}
	})
}

func writeSettlementSummaryCSV(
	settlements bagextract.SettlementInfoMap,
	merged map[bagextract.SettlementID]int,
	scaled map[bagextract.SettlementID]int,
	landAreaBySettlement map[bagextract.SettlementID]int,
	waterAreaBySettlement map[bagextract.SettlementID]int,
	wozBySettlement map[bagextract.SettlementID]int,
	housingBySettlement map[bagextract.SettlementID]int,
	path string,
) {
	optInt := func(m map[bagextract.SettlementID]int, settlementID bagextract.SettlementID) string {
		if value, ok := m[settlementID]; ok {
			return strconv.Itoa(value)
		}
		return ""
	}
	writeCSV(path, func(w *csv.Writer) {
		_ = w.Write([]string{"settlement_id", "name", "residents", "residents_scaled", "area_land_ha", "area_water_ha", "woz_woning", "housing_stock"})
		for _, settlementID := range sortedSettlementIDs(settlements, nil) {
			info := settlements[settlementID]
			_ = w.Write([]string{
				strconv.Itoa(int(settlementID)), info.Name,
				optInt(merged, settlementID),
				optInt(scaled, settlementID),
				optInt(landAreaBySettlement, settlementID),
				optInt(waterAreaBySettlement, settlementID),
				optInt(wozBySettlement, settlementID),
				optInt(housingBySettlement, settlementID),
			})
		}
	})
}

// cbsMunicipalityFor returns the municipality id (first 4 chars of any assigned
// CBS area code) for a settlement, so the comparison aggregates by CBS's
// classification for that year rather than BAG's GEM-WPL relation. This keeps the
// check correct across annexations where BAG and CBS update on different schedules
// (e.g. Weesp → Amsterdam: BAG flipped in the 2022 GEM-WPL update but CBS only
// rebranded buurt codes from 0457xxxx to 0363Sxxx starting with the 2023 KWB edition).
func cbsMunicipalityFor(codes map[util.TrieKey]struct{}) (int32, bool) {
	for code := range codes {
		if id, err := strconv.Atoi(code.Level(0).String()); err == nil {
			return int32(id), true
		}
	}
	return 0, false
}

// resolveSettlementMunicipality returns the municipality id for a settlement, preferring
// the CBS-derived id (so annexations follow CBS's schedule) and falling back to BAG's
// GEM-WPL relation when the settlement has no CBS area coverage.
func resolveSettlementMunicipality(
	settlementID bagextract.SettlementID,
	settlements bagextract.SettlementInfoMap,
	cbsSource sourceData,
) (int32, bool) {
	if municipalityID, ok := cbsMunicipalityFor(cbsSource.codeMap[settlementID]); ok {
		return municipalityID, true
	}
	info, ok := settlements[settlementID]
	if !ok || info.MunicipalityID == -1 {
		return 0, false
	}
	return info.MunicipalityID, true
}

func writeMunicipalityCheckCSV(
	settlements bagextract.SettlementInfoMap,
	merged map[bagextract.SettlementID]int,
	cbsSource sourceData,
	cbsMunicipalityResidents map[int32]int,
	path string,
) {
	type municipalityRow struct {
		municipalityID  int32
		cbsResidents    int
		summedResidents int
		settlementCount int
	}

	byMunicipality := make(map[int32]*municipalityRow)
	for settlementID, residents := range merged {
		municipalityID, ok := resolveSettlementMunicipality(settlementID, settlements, cbsSource)
		if !ok {
			continue
		}
		if byMunicipality[municipalityID] == nil {
			byMunicipality[municipalityID] = &municipalityRow{
				municipalityID: municipalityID,
				cbsResidents:   cbsMunicipalityResidents[municipalityID],
			}
		}
		byMunicipality[municipalityID].summedResidents += residents
		byMunicipality[municipalityID].settlementCount++
	}

	municipalityIDs := make([]int32, 0, len(byMunicipality))
	for id := range byMunicipality {
		municipalityIDs = append(municipalityIDs, id)
	}
	slices.Sort(municipalityIDs)

	writeCSV(path, func(w *csv.Writer) {
		_ = w.Write([]string{"municipality_id", "cbs_residents", "settlement_sum", "settlement_count", "diff", "coverage%"})
		for _, municipalityID := range municipalityIDs {
			row := byMunicipality[municipalityID]
			diff := row.summedResidents - row.cbsResidents
			coverageStr := ""
			if row.cbsResidents > 0 {
				coverageStr = util.FmtFloat1(float64(row.summedResidents) / float64(row.cbsResidents) * 100)
			}
			_ = w.Write([]string{
				fmt.Sprintf("%04d", municipalityID),
				strconv.Itoa(row.cbsResidents),
				strconv.Itoa(row.summedResidents),
				strconv.Itoa(row.settlementCount),
				strconv.Itoa(diff),
				coverageStr,
			})
		}
	})
}

// --- Core pipeline ---

// sourceData holds all computed mapping results for one data source (postcode or CBS area).
type sourceData struct {
	codeMap         map[bagextract.SettlementID]map[util.TrieKey]struct{}
	exclusionMap    map[bagextract.SettlementID]map[util.TrieKey]struct{}
	conflicts       map[util.TrieKey]ConflictInfo
	addressMatchPct map[bagextract.SettlementID]float64
	addressTotal    map[bagextract.SettlementID]int
	rootCodes       map[util.TrieKey]struct{}
	// overlapClusters[X] = settlements that share ≥overlapThreshold BAG addresses with X
	// inside one of the codes assigned to X. Populated only when source = CBS.
	overlapClusters map[bagextract.SettlementID][]bagextract.SettlementID
}

func buildSourceData(
	tree map[util.TrieKey]*AddrNode,
	settlementRemap map[bagextract.SettlementID]bagextract.SettlementID,
	snapOutliers bool,
	settlements bagextract.SettlementInfoMap,
	codeColumnName, compressedPath, allCodesPath string,
) sourceData {
	rootCodes := make(map[util.TrieKey]struct{}, len(tree))
	for root := range tree {
		rootCodes[root] = struct{}{}
	}
	codeMap, conflicts := mapCodesToSettlements(tree, settlementRemap, snapOutliers)
	allCodesMap := codeMap // safe alias: CompressCodeMap returns a new map, never mutates this one
	unmapped := findUnmappedRoots(tree, codeMap)
	exclusionMap := buildExclusionMap(codeMap, tree)
	matchPct, totals := computeAddressStats(codeMap, tree)
	overlap := buildOverlapClusters(allCodesMap, tree)
	codeMap = CompressCodeMap(codeMap, exclusionMap, tree)
	exclusionMap = pruneExclusionMap(exclusionMap, codeMap)
	writeSettlementCodeMapCSV(codeMap, exclusionMap, unmapped, settlements, compressedPath, codeColumnName)
	writeRawCodeMapCSV(allCodesMap, unmapped, settlements, allCodesPath, codeColumnName)
	return sourceData{
		codeMap:         codeMap,
		exclusionMap:    exclusionMap,
		conflicts:       conflicts,
		addressMatchPct: matchPct,
		addressTotal:    totals,
		rootCodes:       rootCodes,
		overlapClusters: overlap,
	}
}

// buildOverlapClusters returns, for each settlement, the peer settlements that share
// ≥overlapThreshold BAG addresses with it inside one of its assigned codes — i.e. the
// neighbours whose territory CBS's wijk also classifies under this settlement. Used
// by resolveCBSConflicts to force a consistent source decision across the cluster.
//
// codeMap here is the pre-compression assignment so we see overlaps at the level the
// trie originally chose, not after sibling groups have been promoted to a parent.
func buildOverlapClusters(
	codeMap map[bagextract.SettlementID]map[util.TrieKey]struct{},
	tree map[util.TrieKey]*AddrNode,
) map[bagextract.SettlementID][]bagextract.SettlementID {
	result := make(map[bagextract.SettlementID][]bagextract.SettlementID)
	for settlementID, codes := range codeMap {
		peers := make(map[bagextract.SettlementID]int)
		for code := range codes {
			node := util.Get(tree, code)
			if node == nil {
				continue
			}
			for nodeSettlementID, count := range node.Value {
				if nodeSettlementID == settlementID {
					continue
				}
				peers[nodeSettlementID] += count
			}
		}
		for peer, addrs := range peers {
			if addrs >= overlapThreshold {
				result[settlementID] = append(result[settlementID], peer)
			}
		}
	}
	return result
}

func generateSettlementResidents(
	year int,
	config cbsextract.Config,
	settlementRemap map[bagextract.SettlementID]bagextract.SettlementID,
	yearExclusions ExclusionSet,
	useAddressFilter bool,
	outputDir string,
	progress util.UpdateFunc,
) error {
	steps := util.NewProgressSteps(progress, cbsStepLabels)
	steps.Set(cbsSteps.LoadingInput)

	bagAddressFile := filepath.Join(outputDir, fmt.Sprintf("bag_%d_08_postcode6_settlement_address_map.csv", year))
	settlementsFile := filepath.Join(outputDir, fmt.Sprintf("bag_%d_08_settlements.csv", year))

	addressFileConfig, hasCBSAddressFile := config.AddressFiles[year]
	if hasCBSAddressFile {
		path := filepath.Join("input/cbs/postcode-huisnummer-cbs", addressFileConfig.File)
		if _, err := os.Stat(path); os.IsNotExist(err) {
			hasCBSAddressFile = false
		}
	}

	// Load input files in parallel.
	type settlementsLoad struct {
		data bagextract.SettlementInfoMap
		err  error
	}
	type addressLoad struct {
		data bagextract.AddressSettlementMap
		err  error
	}
	type cbsAddressLoad struct {
		data cbsextract.PC6AddressMap
		err  error
	}

	settlementsCh := make(chan settlementsLoad, 1)
	addressesCh := make(chan addressLoad, 1)
	cbsAddressCh := make(chan cbsAddressLoad, 1)

	go func() {
		defer func() {
			if r := recover(); r != nil {
				settlementsCh <- settlementsLoad{err: fmt.Errorf("panic loading settlements: %v", r)}
			}
		}()
		data, err := bagextract.ReadSettlementsCSV(settlementsFile)
		settlementsCh <- settlementsLoad{data, err}
	}()
	go func() {
		defer func() {
			if r := recover(); r != nil {
				addressesCh <- addressLoad{err: fmt.Errorf("panic loading BAG addresses: %v", r)}
			}
		}()
		data, err := bagextract.ReadAddressMapCSV(bagAddressFile)
		addressesCh <- addressLoad{data, err}
	}()
	if hasCBSAddressFile {
		go func() {
			defer func() {
				if r := recover(); r != nil {
					cbsAddressCh <- cbsAddressLoad{err: fmt.Errorf("panic loading CBS addresses: %v", r)}
				}
			}()
			data, err := cbsextract.LoadPC6Addresses(year, config.AddressFiles, "input/cbs/postcode-huisnummer-cbs")
			cbsAddressCh <- cbsAddressLoad{data, err}
		}()
	}

	settlementsResult := <-settlementsCh
	addressesResult := <-addressesCh
	if settlementsResult.err != nil {
		return fmt.Errorf("load settlements: %w", settlementsResult.err)
	}
	if addressesResult.err != nil {
		return fmt.Errorf("load BAG addresses: %w", addressesResult.err)
	}

	bagSettlements := settlementsResult.data
	bagAddresses := addressesResult.data

	var cbsAddressMap cbsextract.PC6AddressMap
	if hasCBSAddressFile {
		cbsAddressResult := <-cbsAddressCh
		if cbsAddressResult.err != nil {
			fmt.Fprintf(os.Stderr, "Warning: CBS address map for %d failed: %v — skipping CBS tree\n", year, cbsAddressResult.err)
			hasCBSAddressFile = false
		} else {
			cbsAddressMap = cbsAddressResult.data
		}
	}

	settlementMunicipality := make(map[bagextract.SettlementID]int32, len(bagSettlements))
	for settlementID, info := range bagSettlements {
		settlementMunicipality[settlementID] = info.MunicipalityID
	}

	steps.Set(cbsSteps.BuildingTrees)
	var postcodeFilter cbsextract.PC6AddressMap
	if useAddressFilter && hasCBSAddressFile {
		postcodeFilter = cbsAddressMap
	}
	postcodeTree := BuildPostcodeTree(bagAddresses, settlementMunicipality, postcodeFilter)
	postcodeFilter = nil
	var cbsTree map[util.TrieKey]*AddrNode
	if hasCBSAddressFile {
		cbsTree = BuildCBSTree(bagAddresses, cbsAddressMap, settlementMunicipality)
	}
	cbsAddressMap = nil

	steps.Set(cbsSteps.WritingMaps)
	postcodeSource := buildSourceData(postcodeTree, settlementRemap, true, bagSettlements, "postcode",
		filepath.Join(outputDir, fmt.Sprintf("cbs_bag_%d_postcode_map_compact.csv", year)),
		filepath.Join(outputDir, fmt.Sprintf("cbs_bag_%d_postcode_map.csv", year)),
	)
	postcodeTree = nil

	var cbsSource sourceData
	if cbsTree != nil {
		cbsSource = buildSourceData(cbsTree, settlementRemap, false, bagSettlements, "cbs_id",
			filepath.Join(outputDir, fmt.Sprintf("cbs_bag_%d_cbs_map_compact.csv", year)),
			filepath.Join(outputDir, fmt.Sprintf("cbs_bag_%d_cbs_map.csv", year)),
		)
		cbsTree = nil
	}

	steps.Set(cbsSteps.DecidingSources)
	decisionMap := generateDecisionMap(bagSettlements, postcodeSource, cbsSource, yearExclusions)
	writeDecisionsCSV(postcodeSource.conflicts, bagSettlements, filepath.Join(outputDir, fmt.Sprintf("cbs_bag_%d_postcode_decisions.csv", year)))
	if len(cbsSource.conflicts) > 0 {
		writeDecisionsCSV(cbsSource.conflicts, bagSettlements, filepath.Join(outputDir, fmt.Sprintf("cbs_bag_%d_cbs_decisions.csv", year)))
	}

	steps.Set(cbsSteps.LoadingCBSResidentData)

	type postcodeResidentsLoad struct {
		data cbsextract.PostcodeResidentsMap
		err  error
	}
	type cbsAreaStatsLoad struct {
		data cbsextract.AreaCodeStatsMap
		err  error
	}
	postcodeResidentsCh := make(chan postcodeResidentsLoad, 1)
	cbsAreaStatsCh := make(chan cbsAreaStatsLoad, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				postcodeResidentsCh <- postcodeResidentsLoad{err: fmt.Errorf("panic loading CBS postcode residents: %v", r)}
			}
		}()
		data, err := loadCBSPostcodeResidents(year, config)
		postcodeResidentsCh <- postcodeResidentsLoad{data, err}
	}()
	go func() {
		defer func() {
			if r := recover(); r != nil {
				cbsAreaStatsCh <- cbsAreaStatsLoad{err: fmt.Errorf("panic loading CBS area stats: %v", r)}
			}
		}()
		data, err := loadCBSAreaStats(year, config)
		cbsAreaStatsCh <- cbsAreaStatsLoad{data, err}
	}()
	postcodeResidentsResult := <-postcodeResidentsCh
	cbsAreaStatsResult := <-cbsAreaStatsCh
	if postcodeResidentsResult.err != nil {
		fmt.Fprintf(os.Stderr, "Warning: CBS postcode residents for %d unavailable: %v\n", year, postcodeResidentsResult.err)
	}
	if cbsAreaStatsResult.err != nil {
		fmt.Fprintf(os.Stderr, "Warning: CBS area stats for %d unavailable: %v\n", year, cbsAreaStatsResult.err)
	}

	steps.Set(cbsSteps.ComputingResidents)
	postcodeResidents := computePostcodeSourceResidents(postcodeSource, postcodeResidentsResult.data)
	cbsResidents := computeCBSSourceResidents(cbsSource, cbsAreaStatsResult.data)
	postcodeResidentsResult.data = nil
	cbsAreaStatsResult.data = nil

	decisionMap = applyZeroFallback(decisionMap, postcodeResidents.bySettlement, cbsResidents.bySettlement, yearExclusions)
	merged := mergeResidents(decisionMap, postcodeResidents.bySettlement, cbsResidents.bySettlement)
	bagHousing := bagextract.LoadHousingStats(outputDir, year)

	steps.Set(cbsSteps.WritingOutput)
	if postcodeResidents.bySettlement != nil {
		writeResidentsCSV(postcodeResidents.bySettlement, postcodeResidents.unmapped, postcodeResidents.rawTotal, filepath.Join(outputDir, fmt.Sprintf("cbs_bag_%d_postcode_residents.csv", year)))
	}
	if len(cbsResidents.bySettlement) > 0 {
		writeResidentsCSV(cbsResidents.bySettlement, cbsResidents.unmapped, cbsResidents.rawTotal, filepath.Join(outputDir, fmt.Sprintf("cbs_bag_%d_cbscode_residents.csv", year)))
	}
	writeSettlementDecisionsCSV(
		bagSettlements,
		postcodeSource,
		cbsSource,
		decisionMap,
		filepath.Join(outputDir, fmt.Sprintf("cbs_bag_%d_decisions.csv", year)),
	)
	scaled := scaleResidentsToMunicipality(
		bagSettlements, merged,
		postcodeSource, cbsSource,
		decisionMap, cbsResidents.municipalityResidents, settlementRemap,
	)
	writeSettlementSummaryCSV(
		bagSettlements, merged, scaled,
		cbsResidents.landAreaBySettlement, cbsResidents.waterAreaBySettlement, cbsResidents.wozBySettlement, bagHousing,
		filepath.Join(outputDir, fmt.Sprintf("cbs_bag_%d_summary.csv", year)),
	)
	if len(cbsResidents.municipalityResidents) > 0 {
		writeMunicipalityCheckCSV(
			bagSettlements, merged, cbsSource, cbsResidents.municipalityResidents,
			filepath.Join(outputDir, fmt.Sprintf("cbs_bag_%d_municipality_check.csv", year)),
		)
	}

	steps.Set(cbsSteps.Done)
	return nil
}

func main() {
	outputDir := flag.String("output-dir", "output", "Directory for output CSV files")
	useAddressFilter := flag.Bool("pc6-filter", true, "Restrict postcode map to addresses present in CBS huisnummer data, so both maps share the same address universe")
	flag.Parse()
	yearArgs := flag.Args()

	config, err := cbsextract.LoadConfig("config/cbs_config.json")
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error loading config/cbs_config.json:", err)
		os.Exit(1)
	}

	exclusionsByYear, err := loadExclusions("config/cbs_overrides.csv")
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error loading config/cbs_overrides.csv:", err)
		os.Exit(1)
	}

	settlementRemap, err := readSettlementRemap("config/bag_settlement_splits.json")
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error reading config/bag_settlement_splits.json:", err)
		os.Exit(1)
	}

	var years []int
	if len(yearArgs) > 0 {
		years = util.ParseYears(yearArgs)
	} else {
		allYears := make(map[int]struct{})
		for year := range config.PostcodeDatasets {
			allYears[year] = struct{}{}
		}
		for year := range config.AddressFiles {
			allYears[year] = struct{}{}
		}
		for year := range config.AreaStatsFiles {
			allYears[year] = struct{}{}
		}
		for year := range allYears {
			years = append(years, year)
		}
		slices.Sort(years)
	}

	var processableYears []int
	for _, year := range years {
		critical, optional := checkYearPrerequisites(year, config, *outputDir)
		if len(critical) > 0 {
			fmt.Printf("Skipping %d: missing required files:\n", year)
			for _, filePath := range critical {
				fmt.Printf("  %s\n", filePath)
			}
			continue
		}
		for _, missing := range optional {
			fmt.Fprintf(os.Stderr, "Warning for %d: %s not found — skipping %s\n", year, missing.path, missing.feature)
		}
		processableYears = append(processableYears, year)
	}
	years = processableYears

	if len(years) == 0 {
		fmt.Println("No years to process.")
		return
	}

	workerCount := min(runtime.NumCPU(), len(years))

	fmt.Printf("Started CBS tool for years: %s\n", util.JoinInts(years))

	labels := make([]string, len(years))
	for i, y := range years {
		labels[i] = strconv.Itoa(y)
	}
	bar := util.New(labels)

	semaphore := make(chan struct{}, workerCount)
	var wg sync.WaitGroup
	for i, year := range years {
		progress := bar.Updater(i)
		wg.Add(1)
		semaphore <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-semaphore }()
			if err := generateSettlementResidents(year, config, settlementRemap, exclusionsByYear[year], *useAddressFilter, *outputDir, progress); err != nil {
				bar.SetError(i)
				fmt.Fprintf(os.Stderr, "Year %d failed: %v\n", year, err)
			}
		}()
	}
	wg.Wait()
	bar.Close()
}
