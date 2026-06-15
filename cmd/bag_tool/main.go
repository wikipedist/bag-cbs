package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"bag/bagextract"
	"bag/util"
)

type mappingStepIDs struct {
	WritingSettlements, GatheringAddresses, WritingAddressMap,
	WritingPostcodeCounts, WritingHousingStats, Done util.Step
}

var mappingSteps, mappingStepLabels = util.DefineSteps(func(next func(string) util.Step) mappingStepIDs {
	return mappingStepIDs{
		WritingSettlements:    next("Writing settlements"),
		GatheringAddresses:    next("Gathering address settlements"),
		WritingAddressMap:     next("Writing address map"),
		WritingPostcodeCounts: next("Writing postcode counts"),
		WritingHousingStats:   next("Writing housing stats"),
		Done:                  next(""),
	}
})

func detectLatestExtractDate(bagDir string) (bagextract.BAGDate, bool) {
	pattern := regexp.MustCompile(`^9999WPL(\d{2})(\d{2})(\d{4})$`)
	entries, err := os.ReadDir(bagDir)
	if err != nil {
		return 0, false
	}
	var latest bagextract.BAGDate
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		match := pattern.FindStringSubmatch(entry.Name())
		if match == nil {
			continue
		}
		day, _ := strconv.Atoi(match[1])
		month, _ := strconv.Atoi(match[2])
		year, _ := strconv.Atoi(match[3])
		candidate := bagextract.NewDate(year, month, day)
		if candidate > latest {
			latest = candidate
		}
	}
	return latest, latest != 0
}

func loadOrCache[T any](bagDir string, dataType bagextract.DataType, extractDate bagextract.BAGDate, progress bagextract.ProgressFunc) ([]T, error) {
	extractFolder := dataType.FolderPrefix() + extractDate.FolderSuffix()
	cachePath := filepath.Join("tmp", "bag_"+extractFolder+".gob")

	if progress != nil {
		progress(0, 1, "Reading from cache")
	}
	if data, err := util.Load[T](cachePath); err == nil {
		if progress != nil {
			progress(1, 1, "")
		}
		return data, nil
	}
	util.Delete(cachePath)
	v, err := bagextract.LoadDataType(bagDir, dataType, extractDate, progress)
	if err != nil {
		return nil, err
	}
	data := v.([]T)
	if mkErr := os.MkdirAll("tmp", 0o755); mkErr == nil {
		_ = util.Save(cachePath, data)
	}
	return data, nil
}

func loadAllDataTypes(bagDir string, extractDate bagextract.BAGDate, bar *util.MultiProgressBar) (bagextract.Dataset, error) {
	var dataset bagextract.Dataset
	errs := make([]error, len(bagextract.LoadOrder))
	var wg sync.WaitGroup
	for i, dataType := range bagextract.LoadOrder {
		progress := bagextract.ProgressFunc(bar.Updater(i))
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Each case writes a different Dataset field, so concurrent writes don't race.
			switch dataType {
			case bagextract.DataSettlementMunicipality:
				dataset.SettlementMunicipality, errs[i] = loadOrCache[bagextract.SettlementMunicipalityRef](bagDir, dataType, extractDate, progress)
			case bagextract.DataSettlements:
				dataset.Settlements, errs[i] = loadOrCache[bagextract.Settlement](bagDir, dataType, extractDate, progress)
			case bagextract.DataPublicSpaces:
				dataset.PublicSpaces, errs[i] = loadOrCache[bagextract.PublicSpace](bagDir, dataType, extractDate, progress)
			case bagextract.DataAccommodations:
				dataset.Accommodations, errs[i] = loadOrCache[bagextract.Accommodation](bagDir, dataType, extractDate, progress)
			case bagextract.DataAddresses:
				dataset.Addresses, errs[i] = loadOrCache[bagextract.Address](bagDir, dataType, extractDate, progress)
			default:
				errs[i] = fmt.Errorf("unknown DataType %d", dataType)
			}
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			return bagextract.Dataset{}, fmt.Errorf("load %s: %w", bagextract.LoadOrder[i].FolderPrefix(), err)
		}
	}
	return dataset, nil
}

func writeDateOutputs(entries []bagextract.AddressSettlement, date bagextract.BAGDate, steps *util.ProgressSteps, outputDir string) error {
	dateStr := fmt.Sprintf("%d_%02d", date.Year(), date.Month())

	steps.Set(mappingSteps.WritingAddressMap)
	bagextract.SortAddressSettlements(entries)
	if err := bagextract.WriteAddressMapCSV(entries,
		filepath.Join(outputDir, "bag_"+dateStr+"_postcode6_settlement_address_map.csv")); err != nil {
		return fmt.Errorf("address map %s: %w", date, err)
	}

	steps.Set(mappingSteps.WritingPostcodeCounts)
	if err := bagextract.WriteAddressCountCSV(entries,
		filepath.Join(outputDir, "bag_"+dateStr+"_postcode_settlement_address_count.csv")); err != nil {
		return fmt.Errorf("postcode counts %s: %w", date, err)
	}

	steps.Set(mappingSteps.WritingHousingStats)
	if err := bagextract.WriteHousingStatsCSV(entries,
		filepath.Join(outputDir, "bag_"+dateStr+"_settlement_housing_stats.csv")); err != nil {
		return fmt.Errorf("housing stats %s: %w", date, err)
	}

	steps.Set(mappingSteps.Done)
	return nil
}

func processBatch(dataset bagextract.Dataset, batch []bagextract.BAGDate, steppers []*util.ProgressSteps, bar *util.MultiProgressBar, batchStartIndex int, outputDir string) {
	batchLen := len(batch)

	// Phase 2a: settlement writing + map computing in parallel.
	settlementErrors := make([]error, batchLen)
	var settlementWG sync.WaitGroup
	for j, date := range batch {
		steppers[j].Set(mappingSteps.WritingSettlements)
		settlementWG.Add(1)
		go func() {
			defer settlementWG.Done()
			dateStr := fmt.Sprintf("%d_%02d", date.Year(), date.Month())
			path := filepath.Join(outputDir, "bag_"+dateStr+"_settlements.csv")
			settlementErrors[j] = bagextract.WriteSettlementsCSV(
				dataset.Settlements, dataset.SettlementMunicipality, date, path)
		}()
	}

	var publicSpaceMaps []bagextract.PublicSpacesMap
	var accommodationMaps []bagextract.AccommodationsMap
	var mappingWG sync.WaitGroup
	mappingWG.Add(2)
	go func() {
		defer mappingWG.Done()
		publicSpaceMaps = bagextract.MapPublicSpacesForDates(dataset.PublicSpaces, batch)
	}()
	go func() {
		defer mappingWG.Done()
		accommodationMaps = bagextract.MapAccommodationsForDates(dataset.Accommodations, batch)
	}()

	settlementWG.Wait()
	mappingWG.Wait()

	for j, err := range settlementErrors {
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error writing settlements for %s: %v\n", batch[j], err)
			bar.SetError(batchStartIndex + j)
		}
	}

	// Phase 2b: gather address settlements (single pass over all addresses).
	for _, steps := range steppers {
		steps.Set(mappingSteps.GatheringAddresses)
	}
	dateResults := bagextract.GatherBAGAddressesForDates(dataset.Addresses, publicSpaceMaps, accommodationMaps, batch)
	publicSpaceMaps = nil
	accommodationMaps = nil

	// Phase 2c: write CSV outputs in parallel.
	writeErrors := make([]error, batchLen)
	var writeWG sync.WaitGroup
	for j, date := range batch {
		addressSettlements := dateResults[j]
		writeWG.Add(1)
		go func() {
			defer writeWG.Done()
			writeErrors[j] = writeDateOutputs(addressSettlements, date, steppers[j], outputDir)
		}()
	}
	writeWG.Wait()
	dateResults = nil

	for j, err := range writeErrors {
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error writing outputs for %s: %v\n", batch[j], err)
			bar.SetError(batchStartIndex + j)
		}
	}
}

func main() {
	monthStr := flag.String("month", "1,8", "Query months, comma-separated (e.g. 1,8)")
	day := flag.Int("day", 1, "Query day for each year")
	extractDateStr := flag.String("extract-date", "", "BAG extract date YYYY-MM-DD (auto-detected if omitted)")
	outputDir := flag.String("output-dir", "output", "Directory for output CSV files")
	flag.Parse()

	yearArgs := flag.Args()
	if len(yearArgs) == 0 {
		yearArgs = []string{strconv.Itoa(time.Now().Year() - 1)}
	}
	years := util.ParseYears(yearArgs)
	months := util.ParseIntList(*monthStr)
	if len(months) == 0 {
		months = []int{1, 8}
	}

	var extractDate bagextract.BAGDate
	if *extractDateStr != "" {
		extractDate = bagextract.ParseDate(*extractDateStr)
		if extractDate == 0 {
			fmt.Fprintf(os.Stderr, "Error: invalid --extract-date %q, expected YYYY-MM-DD\n", *extractDateStr)
			os.Exit(1)
		}
	} else {
		var ok bool
		extractDate, ok = detectLatestExtractDate("input/bagextract")
		if !ok {
			fmt.Fprintln(os.Stderr, "Error: could not auto-detect a BAG extract in input/bagextract/. Use --extract-date.")
			os.Exit(1)
		}
		fmt.Printf("Using BAG Extract with date: %s\n", extractDate)
	}

	var dates []bagextract.BAGDate
	for _, year := range years {
		for _, month := range months {
			dates = append(dates, bagextract.NewDate(year, month, *day))
		}
	}

	var futureDateStrs []string
	var validDates []bagextract.BAGDate
	for _, date := range dates {
		if date > extractDate {
			futureDateStrs = append(futureDateStrs, date.String())
		} else {
			validDates = append(validDates, date)
		}
	}
	if len(futureDateStrs) > 0 {
		slices.Sort(futureDateStrs)
		fmt.Printf("Skipping dates after extract date %s: %s\n", extractDate, strings.Join(futureDateStrs, ", "))
	}
	// MapPublicSpacesForDates and MapAccommodationsForDates require ascending order.
	slices.Sort(validDates)
	dates = validDates
	if len(dates) == 0 {
		fmt.Println("No dates to process.")
		return
	}

	datesStr := make([]string, len(dates))
	for i, date := range dates {
		datesStr[i] = fmt.Sprintf("%d-%02d", date.Year(), date.Month())
	}
	fmt.Printf("Started BAG tool — extract: %s, dates: %s\n", extractDate, strings.Join(datesStr, ", "))

	// Phase 1: Load BAG data with progress bar.
	loadLabels := make([]string, len(bagextract.LoadOrder))
	for i, dataType := range bagextract.LoadOrder {
		loadLabels[i] = dataType.FolderPrefix()
	}
	loadBar := util.New(loadLabels)
	dataset, err := loadAllDataTypes("input/bagextract", extractDate, loadBar)
	loadBar.Close()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error loading BAG data: %v\n", err)
		os.Exit(1)
	}

	// Phase 2: Process dates in batches. Each batch parallelises across its dates
	// (settlements write, map computation, output write), so capping at NumCPU keeps
	// per-batch concurrency aligned with available cores.
	batchSize := min(len(dates), runtime.NumCPU())
	fmt.Printf("Processing %d dates in batches of %d\n", len(dates), batchSize)

	mapLabels := make([]string, len(dates))
	for i, date := range dates {
		mapLabels[i] = fmt.Sprintf("%d_%d", date.Year(), date.Month())
	}
	mappingBar := util.New(mapLabels)
	steppers := make([]*util.ProgressSteps, len(dates))
	for i := range dates {
		steppers[i] = util.NewProgressSteps(mappingBar.Updater(i), mappingStepLabels)
	}

	for batchStart := 0; batchStart < len(dates); batchStart += batchSize {
		batchEnd := batchStart + batchSize
		if batchEnd > len(dates) {
			batchEnd = len(dates)
		}
		processBatch(dataset, dates[batchStart:batchEnd], steppers[batchStart:batchEnd], mappingBar, batchStart, *outputDir)
	}
	mappingBar.Close()
}
