package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
)

// List of core languages required when running with --check
// Can be modified later if you want to expand the requirements
var CoreLanguages = []string{"en", "es", "fr", "de", "ar", "it"}

type WikidataResponse struct {
	Entities map[string]Entity `json:"entities"`
}

type Entity struct {
	Sitelinks map[string]Sitelink `json:"sitelinks"`
}

type Sitelink struct {
	Title string `json:"title"`
}

type RootCategory struct {
	ID         int    `json:"id"`
	EnTitle    string `json:"en"`
	LocalTitle string `json:"local"`
}

func main() {
	langFlag := flag.String("lang", "fr", "Target Wikipedia language code")
	dateFlag := flag.String("date", "latest", "Dump date")
	checkFlag := flag.Bool("check", false, "Check translation availability across core languages instead of extracting")
	flag.Parse()

	// 1. Read English categories
	file, err := os.Open("target_categories.txt")
	if err != nil {
		fmt.Println("Error reading target_categories.txt:", err)
		os.Exit(1)
	}
	defer file.Close()

	var enCategories []string
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line != "" {
			enCategories = append(enCategories, line)
		}
	}

	// 2. If --check is passed, run the audit and exit
	if *checkFlag {
		fmt.Printf("Checking translation coverage for %d categories...\n", len(enCategories))
		if err := CheckTranslations(enCategories); err != nil {
			fmt.Printf("Error checking translations: %v\n", err)
			os.Exit(1)
		}
		os.Exit(0)
	}

	fmt.Printf("Translating %d roots to '%s'...\n", len(enCategories), *langFlag)

	// 3. Normal Execution: Fetch Translations
	localizedRoots, err := TranslateCategories(enCategories, *langFlag)
	if err != nil {
		fmt.Printf("Error fetching translations: %v\n", err)
		os.Exit(1)
	}

	// 4. Save to JSON
	outDir := fmt.Sprintf("./graphs/%s/%s", *langFlag, *dateFlag)
	_ = os.MkdirAll(outDir, os.ModePerm)
	
	outFile, _ := os.Create(outDir + "/translated_roots.json")
	defer outFile.Close()
	json.NewEncoder(outFile).Encode(localizedRoots)

	fmt.Printf("Saved %d successfully translated roots to %s/translated_roots.json\n", len(localizedRoots), outDir)
}

// fetchWikidataChunked handles Wikidata's hard limit of 50 titles per API request
// by breaking large lists into safe chunks and merging the JSON responses.
func fetchWikidataChunked(enTitles []string, siteFilter string) (*WikidataResponse, error) {
	mergedData := &WikidataResponse{
		Entities: make(map[string]Entity),
	}

	const chunkSize = 50
	for i := 0; i < len(enTitles); i += chunkSize {
		end := i + chunkSize
		if end > len(enTitles) {
			end = len(enTitles)
		}

		titlesParam := strings.Join(enTitles[i:end], "|")
		apiURL := fmt.Sprintf(
			"https://www.wikidata.org/w/api.php?action=wbgetentities&sites=enwiki&titles=%s&props=sitelinks&sitefilter=%s&format=json",
			url.QueryEscape(titlesParam), siteFilter,
		)

		req, _ := http.NewRequest("GET", apiURL, nil)
		req.Header.Set("User-Agent", "WikiGraphExtractorBot/2.0")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return nil, err
		}

		if resp.StatusCode != http.StatusOK {
			bodyBytes, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			return nil, fmt.Errorf("API returned HTTP %d: %s", resp.StatusCode, string(bodyBytes))
		}

		var data WikidataResponse
		if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
			resp.Body.Close()
			return nil, err
		}
		resp.Body.Close()

		for k, v := range data.Entities {
			mergedData.Entities[k] = v
		}
	}

	return mergedData, nil
}

func CheckTranslations(enTitles []string) error {
	var siteFilters []string
	for _, l := range CoreLanguages {
		siteFilters = append(siteFilters, l+"wiki")
	}
	filterStr := strings.Join(siteFilters, "|")

	data, err := fetchWikidataChunked(enTitles, filterStr)
	if err != nil {
		return err
	}

	fmt.Printf("\n--- Translation Coverage Check ---\n")
	fmt.Printf("Required Languages: %s\n\n", strings.Join(CoreLanguages, ", "))

	results := make(map[string][]string)

	for _, entity := range data.Entities {
		enLink, hasEn := entity.Sitelinks["enwiki"]
		if !hasEn {
			continue
		}
		
		var missing []string
		for _, lang := range CoreLanguages {
			wikiCode := lang + "wiki"
			if _, exists := entity.Sitelinks[wikiCode]; !exists {
				missing = append(missing, lang)
			}
		}
		results[enLink.Title] = missing
	}

	allPerfect := true
	for _, title := range enTitles {
		missingLangs, found := results[title]
		
		if !found {
			fmt.Printf("❌ %s: Not found in Wikidata at all!\n", title)
			allPerfect = false
			continue
		}

		if len(missingLangs) != 0 {
			// fmt.Printf("✅ %s: All %d languages present.\n", title, len(CoreLanguages))
		// } else {
			fmt.Printf("⚠️  %s: Missing %d languages (%s)\n", title, len(missingLangs), strings.Join(missingLangs, ", "))
			allPerfect = false
		}
	}

	if allPerfect {
		fmt.Println("\nSuccess! All categories are widely translated across the core languages.")
	} else {
		fmt.Println("\nWarning: Some categories are missing translations in core languages.")
	}

	return nil
}

func TranslateCategories(enTitles []string, targetLang string) ([]RootCategory, error) {
	targetWiki := targetLang + "wiki"
	siteFilter := fmt.Sprintf("enwiki|%s", targetWiki)

	data, err := fetchWikidataChunked(enTitles, siteFilter)
	if err != nil {
		return nil, err
	}

	var roots []RootCategory
	idCounter := 0

	for _, entity := range data.Entities {
		enLink, hasEn := entity.Sitelinks["enwiki"]
		targetLink, hasTarget := entity.Sitelinks[targetWiki]

		if hasEn && hasTarget {
			parts := strings.SplitN(targetLink.Title, ":", 2)
			cleanTitle := parts[len(parts)-1]
			cleanTitle = strings.ReplaceAll(cleanTitle, " ", "_")

			roots = append(roots, RootCategory{
				ID:         idCounter,
				EnTitle:    enLink.Title,
				LocalTitle: cleanTitle,
			})
			idCounter++
		} else if hasEn {
			fmt.Fprintf(os.Stderr, "Warning: No '%s' translation found for %s\n", targetLang, enLink.Title)
		}
	}
	return roots, nil
}
