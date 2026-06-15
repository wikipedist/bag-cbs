package cbsextract

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
)

type jsonPostcodeN struct {
	File  string `json:"file"`
	Query string `json:"query"`
}

type jsonPostcodeDataset struct {
	PC4 jsonPostcodeN `json:"pc4"`
	PC5 jsonPostcodeN `json:"pc5"`
	PC6 jsonPostcodeN `json:"pc6"`
}

type jsonAddressFile struct {
	File       string `json:"file"`
	Delimiter  string `json:"delimiter"`
	ZipMember  string `json:"zip_member"`
	CBSCodeCol *int   `json:"cbs_code_col"`
}

type jsonConfig struct {
	PostcodeDatasets map[string]jsonPostcodeDataset `json:"postcode_datasets"`
	AddressFiles     map[string]jsonAddressFile     `json:"address_files"`
	AreaStatsFiles   map[string]string              `json:"area_stats_files"`
}

// LoadConfig reads cbs_config.json and returns the parsed configuration.
func LoadConfig(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read %s: %w", path, err)
	}
	var raw jsonConfig
	if err := json.Unmarshal(data, &raw); err != nil {
		return Config{}, fmt.Errorf("parse %s: %w", path, err)
	}

	config := Config{
		PostcodeDatasets: make(map[int]PostcodeDataset, len(raw.PostcodeDatasets)),
		AddressFiles:     make(map[int]AddressFileDataset, len(raw.AddressFiles)),
		AreaStatsFiles:   make(map[int]string, len(raw.AreaStatsFiles)),
	}

	for yearStr, dataset := range raw.PostcodeDatasets {
		year, err := strconv.Atoi(yearStr)
		if err != nil {
			continue
		}
		config.PostcodeDatasets[year] = PostcodeDataset{
			PC4: PostcodeNDataset{File: dataset.PC4.File, Query: dataset.PC4.Query},
			PC5: PostcodeNDataset{File: dataset.PC5.File, Query: dataset.PC5.Query},
			PC6: PostcodeNDataset{File: dataset.PC6.File, Query: dataset.PC6.Query},
		}
	}

	for yearStr, addressFileEntry := range raw.AddressFiles {
		year, err := strconv.Atoi(yearStr)
		if err != nil {
			continue
		}
		cbsCodeColumn := 2
		if addressFileEntry.CBSCodeCol != nil {
			cbsCodeColumn = *addressFileEntry.CBSCodeCol
		}
		config.AddressFiles[year] = AddressFileDataset{
			File:          addressFileEntry.File,
			Delimiter:     addressFileEntry.Delimiter,
			ZipMember:     addressFileEntry.ZipMember,
			CBSCodeColumn: cbsCodeColumn,
		}
	}

	for yearStr, file := range raw.AreaStatsFiles {
		year, err := strconv.Atoi(yearStr)
		if err != nil {
			continue
		}
		config.AreaStatsFiles[year] = file
	}

	return config, nil
}
