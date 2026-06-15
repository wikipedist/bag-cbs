package main

import (
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"sync"

	"bag/bagextract"
	"bag/cbsextract"
	"bag/util"
)

// generateDecisionMap decides whether each settlement uses postcode or CBS area data.
//
// The base decision is per-settlement: prefer the source that covers more of the
// settlement's addresses, falling back to "fewer codes" as a tie-break.
//
// On top of that, a conflict pass forces consistency *only where it matters*: when a
// CBS-decided settlement's wijk visibly spans into other BAG settlements (e.g. Midsland
// on Terschelling whose wijk 009301 also contains six adjacent hamlets, or Kerkrade
// whose wijk includes part of Eygelshoven), the overlapping settlements form a cluster
// and the cluster commits to a single source. This kills the double-count without
// disturbing clean per-settlement decisions (Berkel-Enschot / Delfgauw etc.) whose CBS
// area really only contains their own addresses.
func generateDecisionMap(
	settlements bagextract.SettlementInfoMap,
	postcodeSource sourceData,
	cbsSource sourceData,
	exclusions ExclusionSet,
) map[bagextract.SettlementID]cbsextract.CBSDataType {
	result := make(map[bagextract.SettlementID]cbsextract.CBSDataType, len(settlements))
	for settlementID := range settlements {
		postcodeCodeCount := len(postcodeSource.codeMap[settlementID])
		cbsAreaCodeCount := len(cbsSource.codeMap[settlementID])
		if exclusions[settlementID] == cbsextract.CBSDataPostcode {
			postcodeCodeCount = 0
		}
		if exclusions[settlementID] == cbsextract.CBSDataCBS {
			cbsAreaCodeCount = 0
		}
		switch {
		case postcodeCodeCount == 0 && cbsAreaCodeCount == 0:
			result[settlementID] = cbsextract.CBSDataNone
		case postcodeCodeCount == 0:
			result[settlementID] = cbsextract.CBSDataCBS
		case cbsAreaCodeCount == 0:
			result[settlementID] = cbsextract.CBSDataPostcode
		default:
			// Prefer the source that covers more settlement addresses.
			// settlementAddressCount = total × matchPct / 100 = the absolute count of
			// source addresses that fall inside this settlement.
			postcodeSettlementAddresses := float64(postcodeSource.addressTotal[settlementID]) * postcodeSource.addressMatchPct[settlementID] / 100
			cbsSettlementAddresses := float64(cbsSource.addressTotal[settlementID]) * cbsSource.addressMatchPct[settlementID] / 100
			largerCoverage := max(postcodeSettlementAddresses, cbsSettlementAddresses)
			coverageDiff := math.Abs(cbsSettlementAddresses - postcodeSettlementAddresses)
			// Within 1% of each other: fall back to code-count tiebreaker.
			// Fewer codes = more concentrated mapping; prefer CBS. Equal count also favors CBS.
			coverageIsSimilar := largerCoverage == 0 || coverageDiff/largerCoverage < 0.01
			switch {
			case !coverageIsSimilar && cbsSettlementAddresses > postcodeSettlementAddresses:
				result[settlementID] = cbsextract.CBSDataCBS
			case !coverageIsSimilar:
				result[settlementID] = cbsextract.CBSDataPostcode
			case cbsAreaCodeCount > postcodeCodeCount:
				result[settlementID] = cbsextract.CBSDataPostcode
			default:
				result[settlementID] = cbsextract.CBSDataCBS
			}
		}
	}

	resolveCBSConflicts(result, settlements, postcodeSource, cbsSource, exclusions)
	return result
}

// overlapThreshold is the minimum number of out-of-settlement BAG addresses a CBS
// area must contain before it counts as overlap. 50 catches the smallest hamlet
// while ignoring the inevitable couple of stray addresses CBS misclassifies along
// every settlement boundary.
const overlapThreshold = 50

// resolveCBSConflicts mutates `decisions` in place: any CBS-decided settlement whose
// assigned CBS codes contain a non-trivial number of addresses from *other* settlements
// joins those settlements into a cluster, and the whole cluster commits to a single
// source so we don't sum overlapping territory twice.
func resolveCBSConflicts(
	decisions map[bagextract.SettlementID]cbsextract.CBSDataType,
	settlements bagextract.SettlementInfoMap,
	postcodeSource sourceData,
	cbsSource sourceData,
	exclusions ExclusionSet,
) {
	if cbsSource.overlapClusters == nil {
		return
	}
	clusterer := newUnionFind()
	for settlementID, peers := range cbsSource.overlapClusters {
		if decisions[settlementID] != cbsextract.CBSDataCBS {
			continue
		}
		for _, peer := range peers {
			clusterer.union(settlementID, peer)
		}
	}
	for _, members := range clusterer.clusters() {
		if len(members) < 2 {
			continue
		}
		postcodeVotes, cbsVotes := 0, 0
		var postcodeCoverage, cbsCoverage float64
		for _, settlementID := range members {
			postcodeExcluded := exclusions[settlementID] == cbsextract.CBSDataPostcode
			cbsExcluded := exclusions[settlementID] == cbsextract.CBSDataCBS
			switch decisions[settlementID] {
			case cbsextract.CBSDataPostcode:
				postcodeVotes++
			case cbsextract.CBSDataCBS:
				cbsVotes++
			}
			if !postcodeExcluded {
				postcodeCoverage += float64(postcodeSource.addressTotal[settlementID]) * postcodeSource.addressMatchPct[settlementID] / 100
			}
			if !cbsExcluded {
				cbsCoverage += float64(cbsSource.addressTotal[settlementID]) * cbsSource.addressMatchPct[settlementID] / 100
			}
		}
		var chosen cbsextract.CBSDataType
		switch {
		case postcodeVotes > cbsVotes:
			chosen = cbsextract.CBSDataPostcode
		case cbsVotes > postcodeVotes:
			chosen = cbsextract.CBSDataCBS
		case postcodeCoverage >= cbsCoverage:
			chosen = cbsextract.CBSDataPostcode
		default:
			chosen = cbsextract.CBSDataCBS
		}
		for _, settlementID := range members {
			postcodeAvailable := len(postcodeSource.codeMap[settlementID]) > 0 && exclusions[settlementID] != cbsextract.CBSDataPostcode
			cbsAvailable := len(cbsSource.codeMap[settlementID]) > 0 && exclusions[settlementID] != cbsextract.CBSDataCBS
			switch {
			case chosen == cbsextract.CBSDataPostcode && postcodeAvailable:
				decisions[settlementID] = cbsextract.CBSDataPostcode
			case chosen == cbsextract.CBSDataCBS && cbsAvailable:
				decisions[settlementID] = cbsextract.CBSDataCBS
			default:
				// Chosen source unavailable for this settlement — CBS folded it into a
				// neighbour's wijk, or postcode has no data. Don't fall back, because
				// that would reintroduce the very overlap we're trying to remove.
				decisions[settlementID] = cbsextract.CBSDataNone
			}
		}
	}
}

type unionFind struct {
	parent map[bagextract.SettlementID]bagextract.SettlementID
}

func newUnionFind() *unionFind {
	return &unionFind{parent: make(map[bagextract.SettlementID]bagextract.SettlementID)}
}

func (u *unionFind) find(x bagextract.SettlementID) bagextract.SettlementID {
	if _, ok := u.parent[x]; !ok {
		u.parent[x] = x
		return x
	}
	root := x
	for u.parent[root] != root {
		root = u.parent[root]
	}
	for u.parent[x] != root {
		u.parent[x], x = root, u.parent[x]
	}
	return root
}

func (u *unionFind) union(a, b bagextract.SettlementID) {
	ra, rb := u.find(a), u.find(b)
	if ra != rb {
		u.parent[ra] = rb
	}
}

func (u *unionFind) clusters() map[bagextract.SettlementID][]bagextract.SettlementID {
	out := make(map[bagextract.SettlementID][]bagextract.SettlementID)
	for x := range u.parent {
		r := u.find(x)
		out[r] = append(out[r], x)
	}
	return out
}

// applyZeroFallback switches a settlement to the other source when the chosen source
// has no resident data but the other source does.
func applyZeroFallback(
	decisions map[bagextract.SettlementID]cbsextract.CBSDataType,
	postcodeResidents map[bagextract.SettlementID]int,
	cbsResidents map[bagextract.SettlementID]int,
	exclusions ExclusionSet,
) map[bagextract.SettlementID]cbsextract.CBSDataType {
	result := make(map[bagextract.SettlementID]cbsextract.CBSDataType, len(decisions))
	for settlementID, decision := range decisions {
		postcodeHasData := postcodeResidents[settlementID] > 0
		cbsHasData := cbsResidents[settlementID] > 0
		postcodeAllowed := exclusions[settlementID] != cbsextract.CBSDataPostcode
		cbsAllowed := exclusions[settlementID] != cbsextract.CBSDataCBS

		switch {
		case decision == cbsextract.CBSDataPostcode && !postcodeHasData && cbsHasData && cbsAllowed:
			result[settlementID] = cbsextract.CBSDataCBS
		case decision == cbsextract.CBSDataCBS && !cbsHasData && postcodeHasData && postcodeAllowed:
			result[settlementID] = cbsextract.CBSDataPostcode
		default:
			result[settlementID] = decision
		}
	}
	return result
}

// mergeResidents returns the final resident count per settlement by picking
// the value from whichever source was decided upon.
func mergeResidents(
	decisions map[bagextract.SettlementID]cbsextract.CBSDataType,
	postcodeResidents map[bagextract.SettlementID]int,
	cbsResidents map[bagextract.SettlementID]int,
) map[bagextract.SettlementID]int {
	result := make(map[bagextract.SettlementID]int)
	for settlementID, decision := range decisions {
		switch decision {
		case cbsextract.CBSDataCBS:
			if residentCount, ok := cbsResidents[settlementID]; ok {
				result[settlementID] = residentCount
			}
		case cbsextract.CBSDataPostcode:
			if residentCount, ok := postcodeResidents[settlementID]; ok {
				result[settlementID] = residentCount
			}
		}
	}
	return result
}

// municipalityGroup collects the settlements assigned to one municipality together with
// the running sum of their unscaled resident counts, used as the baseline against which
// the municipality's residual is computed.
type municipalityGroup struct {
	settlementIDs     []bagextract.SettlementID
	mergedResidentSum int
}

// groupSettlementsByMunicipality buckets settlements into per-municipality groups.
// Split-primary settlements (canonical IDs whose `merged` count spans two municipalities)
// are excluded — attributing their whole count to one host would skew that municipality's
// residual, so they pass through scaling unchanged.
func groupSettlementsByMunicipality(
	merged map[bagextract.SettlementID]int,
	splitPrimaries map[bagextract.SettlementID]struct{},
	settlements bagextract.SettlementInfoMap,
	cbsSource sourceData,
) map[int32]*municipalityGroup {
	result := make(map[int32]*municipalityGroup)
	for settlementID, residents := range merged {
		if _, isSplit := splitPrimaries[settlementID]; isSplit {
			continue
		}
		municipalityID, ok := resolveSettlementMunicipality(settlementID, settlements, cbsSource)
		if !ok {
			continue
		}
		group := result[municipalityID]
		if group == nil {
			group = &municipalityGroup{}
			result[municipalityID] = group
		}
		group.settlementIDs = append(group.settlementIDs, settlementID)
		group.mergedResidentSum += residents
	}
	return result
}

// residualShareWeight returns one settlement's share weight for residual redistribution:
// (1 − match%) × addresses of the chosen source. A 100% confident match yields 0 and so
// absorbs no residual; a fuzzy match with many addresses absorbs the most.
func residualShareWeight(
	settlementID bagextract.SettlementID,
	decisions map[bagextract.SettlementID]cbsextract.CBSDataType,
	postcodeSource sourceData,
	cbsSource sourceData,
) float64 {
	var matchPct float64
	var addresses int
	switch decisions[settlementID] {
	case cbsextract.CBSDataPostcode:
		matchPct = postcodeSource.addressMatchPct[settlementID]
		addresses = postcodeSource.addressTotal[settlementID]
	case cbsextract.CBSDataCBS:
		matchPct = cbsSource.addressMatchPct[settlementID]
		addresses = cbsSource.addressTotal[settlementID]
	}
	confidence := min(1.0, matchPct/100)
	return (1 - confidence) * float64(addresses)
}

// scaleResidentsToMunicipality returns a per-settlement resident count adjusted so the
// settlement sums match each municipality's official CBS total. The residual is
// distributed weighted by (1 − match%) × addresses of the chosen source — confident
// matches are barely touched, unconfident matches absorb the boundary error.
//
// Pass-through cases (returned value equals `merged` for these settlements):
//   - Municipality has no official CBS total.
//   - All settlements in the municipality are 100% confident (sum of weights = 0).
//   - Settlement is a split primary (alias→primary spanning two municipalities); its
//     count covers both, so neither host's residual can attribute it cleanly.
func scaleResidentsToMunicipality(
	settlements bagextract.SettlementInfoMap,
	merged map[bagextract.SettlementID]int,
	postcodeSource sourceData,
	cbsSource sourceData,
	decisions map[bagextract.SettlementID]cbsextract.CBSDataType,
	cbsMunicipalityResidents map[int32]int,
	settlementRemap map[bagextract.SettlementID]bagextract.SettlementID,
) map[bagextract.SettlementID]int {
	splitPrimaries := make(map[bagextract.SettlementID]struct{}, len(settlementRemap))
	for _, primary := range settlementRemap {
		splitPrimaries[primary] = struct{}{}
	}
	groups := groupSettlementsByMunicipality(merged, splitPrimaries, settlements, cbsSource)
	result := maps.Clone(merged)

	for municipalityID, group := range groups {
		officialTotal, ok := cbsMunicipalityResidents[municipalityID]
		if !ok || officialTotal == 0 {
			continue
		}
		residual := officialTotal - group.mergedResidentSum
		if residual == 0 {
			continue
		}
		weights := make([]float64, len(group.settlementIDs))
		sumWeights := 0.0
		for i, settlementID := range group.settlementIDs {
			weights[i] = residualShareWeight(settlementID, decisions, postcodeSource, cbsSource)
			sumWeights += weights[i]
		}
		if sumWeights == 0 {
			continue
		}
		for i, settlementID := range group.settlementIDs {
			delta := float64(residual) * weights[i] / sumWeights
			scaled := int(math.Round(float64(merged[settlementID]) + delta))
			result[settlementID] = max(0, scaled)
		}
	}
	return result
}

// computeWOZBySettlement returns a population-weighted average WOZ home value per settlement.
// Codes with no WOZ data (AvgHomeValueWOZ == 0) are excluded from the average.
func computeWOZBySettlement(
	codeMap map[bagextract.SettlementID]map[util.TrieKey]struct{},
	stats cbsextract.AreaCodeStatsMap,
) map[bagextract.SettlementID]int {
	result := make(map[bagextract.SettlementID]int, len(codeMap))
	for settlementID, codes := range codeMap {
		weightedSum := 0
		totalWeight := 0
		for code := range codes {
			areaCode, ok := code.(cbsextract.CBSAreaCode)
			if !ok {
				continue
			}
			stat, ok := stats[areaCode]
			if !ok || stat.AvgHomeValueWOZ <= 0 || stat.Residents <= 0 {
				continue
			}
			weightedSum += stat.AvgHomeValueWOZ * stat.Residents
			totalWeight += stat.Residents
		}
		if totalWeight > 0 {
			// g_wozbag is already in units of €1,000; round the weighted average to the nearest integer.
			result[settlementID] = int(math.Round(float64(weightedSum) / float64(totalWeight)))
		}
	}
	return result
}

// sumCodeValuesBySettlement sums per-code integer values into per-settlement totals.
// Used for residents, land area, and water area — anything where a parent code's value
// equals the sum of its children. For codes split across settlements (a root with
// excluded sub-codes), it computes root-total-minus-excluded rather than summing the
// included sub-codes; this keeps fewer independent CBS rounding terms (resident counts
// are rounded to 5 per cell).
// Example: municipality 1000 residents, excluded district 200 → settlement gets 800.
func sumCodeValuesBySettlement(
	codeMap map[bagextract.SettlementID]map[util.TrieKey]struct{},
	exclusionMap map[bagextract.SettlementID]map[util.TrieKey]struct{},
	valuesByCode map[util.TrieKey]int,
) map[bagextract.SettlementID]int {
	result := make(map[bagextract.SettlementID]int, len(codeMap))

	for settlementID, codes := range codeMap {
		excludedCodes := exclusionMap[settlementID]

		// sharedRoots: root-level codes that are split across multiple settlements
		// (evidenced by having excluded sub-codes). For these we use root-total minus
		// excluded sub-codes rather than summing our included sub-codes directly.
		// buildExclusionMap only produces depth >= 1 codes, so every excluded code has a root.
		sharedRoots := make(map[util.TrieKey]struct{})
		sharedRootValues := make(map[util.TrieKey]int)
		excludedSubcodeSum := 0
		for code := range excludedCodes {
			if value, ok := valuesByCode[code]; ok {
				excludedSubcodeSum += value
			}
			root := code.Level(0)
			if _, ok := sharedRoots[root]; !ok {
				sharedRoots[root] = struct{}{}
				if value, ok := valuesByCode[root]; ok {
					sharedRootValues[root] = value
				}
			}
		}

		exclusiveSum := 0
		for code := range codes {
			if _, ok := sharedRoots[code.Level(0)]; ok {
				continue // handled via root-total minus excluded
			}
			if value, ok := valuesByCode[code]; ok {
				exclusiveSum += value
			}
		}

		sharedRootTotal := 0
		for _, value := range sharedRootValues {
			sharedRootTotal += value
		}
		sharedSum := sharedRootTotal - excludedSubcodeSum
		if sharedSum >= 0 {
			result[settlementID] = exclusiveSum + sharedSum
		}
	}
	return result
}

// unmappedResidentsTotal returns the unmapped residents (root-level total minus what
// was assigned to settlements, clamped to 0) and the raw root-level total.
func unmappedResidentsTotal(
	residentsByCode map[util.TrieKey]int,
	roots map[util.TrieKey]struct{},
	assigned map[bagextract.SettlementID]int,
) (unmapped, rawTotal int) {
	for root := range roots {
		rawTotal += residentsByCode[root]
	}
	assignedTotal := 0
	for _, residentCount := range assigned {
		assignedTotal += residentCount
	}
	unmapped = max(0, rawTotal-assignedTotal)
	return
}

func loadCBSPostcodeResidents(year int, config cbsextract.Config) (cbsextract.PostcodeResidentsMap, error) {
	dataset, ok := config.PostcodeDatasets[year]
	if !ok {
		return nil, fmt.Errorf("no postcode dataset for year %d", year)
	}
	baseDir := "input/cbs/kerncijfers-postcode"

	type result struct {
		data cbsextract.PostcodeResidentsMap
		err  error
	}
	datasets := []cbsextract.PostcodeNDataset{dataset.PC6, dataset.PC5, dataset.PC4}
	results := make([]result, len(datasets))
	var wg sync.WaitGroup
	for i, postcodeDataset := range datasets {
		if postcodeDataset.File == "" {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					results[i] = result{err: fmt.Errorf("panic loading %s: %v", postcodeDataset.File, r)}
				}
			}()
			data, err := cbsextract.ReadPostcodeResidents(filepath.Join(baseDir, postcodeDataset.File), postcodeDataset.Query)
			results[i] = result{data, err}
		}()
	}
	wg.Wait()

	combined := make(cbsextract.PostcodeResidentsMap)
	var lastErr error
	for _, loadResult := range results {
		if loadResult.err != nil {
			lastErr = loadResult.err
			continue
		}
		for postcode, residentCount := range loadResult.data {
			combined[postcode] = residentCount
		}
	}
	if len(combined) == 0 {
		return nil, lastErr
	}
	return combined, nil
}

func loadCBSAreaStats(year int, config cbsextract.Config) (cbsextract.AreaCodeStatsMap, error) {
	dir := "input/cbs/kerncijfers-cbs-wijk-buurt"
	if file, ok := config.AreaStatsFiles[year]; ok {
		return cbsextract.ReadNeighborhoodStatsXLSX(filepath.Join(dir, file))
	}
	base := filepath.Join(dir, fmt.Sprintf("kwb-%d", year))
	for _, ext := range []string{".xlsx", ".xls"} {
		if _, err := os.Stat(base + ext); err == nil {
			return cbsextract.ReadNeighborhoodStatsXLSX(base + ext)
		}
	}
	return nil, fmt.Errorf("no kwb data found for %d (expected kwb-%d.xlsx or .xls)", year, year)
}

// postcodeResidentData holds per-settlement resident counts derived from the postcode source.
type postcodeResidentData struct {
	bySettlement map[bagextract.SettlementID]int
	unmapped     int
	rawTotal     int
}

func computePostcodeSourceResidents(
	mapping sourceData,
	rawResidents cbsextract.PostcodeResidentsMap,
) postcodeResidentData {
	if rawResidents == nil {
		return postcodeResidentData{}
	}
	residentsByCode := make(map[util.TrieKey]int, len(rawResidents))
	for code, residentCount := range rawResidents {
		residentsByCode[code] = residentCount
	}
	bySettlement := sumCodeValuesBySettlement(mapping.codeMap, mapping.exclusionMap, residentsByCode)
	unmapped, rawTotal := unmappedResidentsTotal(residentsByCode, mapping.rootCodes, bySettlement)
	return postcodeResidentData{bySettlement: bySettlement, unmapped: unmapped, rawTotal: rawTotal}
}

// cbsResidentData holds per-settlement resident and area counts derived from the CBS area source.
type cbsResidentData struct {
	bySettlement          map[bagextract.SettlementID]int
	landAreaBySettlement  map[bagextract.SettlementID]int
	waterAreaBySettlement map[bagextract.SettlementID]int
	wozBySettlement       map[bagextract.SettlementID]int
	municipalityResidents map[int32]int
	unmapped              int
	rawTotal              int
}

func computeCBSSourceResidents(
	mapping sourceData,
	stats cbsextract.AreaCodeStatsMap,
) cbsResidentData {
	if mapping.codeMap == nil || stats == nil {
		return cbsResidentData{}
	}
	residentsByCode := make(map[util.TrieKey]int, len(stats))
	landAreaByCode := make(map[util.TrieKey]int, len(stats))
	waterAreaByCode := make(map[util.TrieKey]int, len(stats))
	municipalityResidents := make(map[int32]int)
	for code, stat := range stats {
		residentsByCode[code] = stat.Residents
		landAreaByCode[code] = stat.AreaLandHectares
		waterAreaByCode[code] = stat.AreaWaterHectares
		if len(code) == 4 {
			if municipalityID, err := strconv.Atoi(string(code)); err == nil {
				municipalityResidents[int32(municipalityID)] = stat.Residents
			}
		}
	}
	bySettlement := sumCodeValuesBySettlement(mapping.codeMap, mapping.exclusionMap, residentsByCode)
	unmapped, rawTotal := unmappedResidentsTotal(residentsByCode, mapping.rootCodes, bySettlement)
	return cbsResidentData{
		bySettlement:          bySettlement,
		landAreaBySettlement:  sumCodeValuesBySettlement(mapping.codeMap, mapping.exclusionMap, landAreaByCode),
		waterAreaBySettlement: sumCodeValuesBySettlement(mapping.codeMap, mapping.exclusionMap, waterAreaByCode),
		wozBySettlement:       computeWOZBySettlement(mapping.codeMap, stats),
		municipalityResidents: municipalityResidents,
		unmapped:              unmapped,
		rawTotal:              rawTotal,
	}
}
