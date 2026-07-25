package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
)

// ... [Keep the structs exactly the same] ...
type WikidataResponse struct {
	Entities map[string]Entity `json:"entities"`
}

type Entity struct {
	Sitelinks map[string]Sitelink `json:"sitelinks"`
}

type Sitelink struct {
	Title string `json:"title"`
}

// TranslateCategories takes English titles and returns a map of [English] -> [Target Language]
func TranslateCategories(enTitles []string, targetLang string) (map[string]string, error) {
	targetWiki := targetLang + "wiki"
	titlesParam := strings.Join(enTitles, "|")
	siteFilter := fmt.Sprintf("enwiki|%s", targetWiki)
	
	apiURL := fmt.Sprintf(
		"https://www.wikidata.org/w/api.php?action=wbgetentities&sites=enwiki&titles=%s&props=sitelinks&sitefilter=%s&format=json",
		url.QueryEscape(titlesParam), siteFilter,
	)

	// 1. Create a custom request instead of using http.Get
	req, err := http.NewRequest("GET", apiURL, nil)
	if err != nil {
		return nil, err
	}

	// 2. Set a polite User-Agent (WMF policy requires this)
	req.Header.Set("User-Agent", "WikiGraphExtractorBot/1.0 (https://example.com/bot; user@example.com) Go-http-client")

	// 3. Execute the request
	client := &http.Client{}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	// 4. Catch non-200 responses before the JSON decoder chokes on them
	if resp.StatusCode != http.StatusOK {
		bodyBytes, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("API returned HTTP %d: %s", resp.StatusCode, string(bodyBytes))
	}

	var data WikidataResponse
	if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
		return nil, err
	}

	roots := make(map[string]string)

	for _, entity := range data.Entities {
		enLink, hasEn := entity.Sitelinks["enwiki"]
		targetLink, hasTarget := entity.Sitelinks[targetWiki]

		if hasEn && hasTarget {
			roots[enLink.Title] = targetLink.Title
		} else if hasEn {
			fmt.Fprintf(os.Stderr, "Warning: No '%s' translation found for %s\n", targetLang, enLink.Title)
		}
	}

	return roots, nil
}

func main() {
	langFlag := flag.String("lang", "fr", "Target Wikipedia language code (e.g., fr, de, es)")
	flag.Parse()

	englishCategories := []string{
		// Original 20
		"Category:Geography", "Category:History", "Category:Science",
		"Category:Technology", "Category:Nature", "Category:Mathematics",
		"Category:Health", "Category:The arts", "Category:Literature",
		"Category:Music", "Category:Entertainment", "Category:Sports",
		"Category:Food and drink", "Category:People", "Category:Politics",
		"Category:Religion", "Category:Philosophy", "Category:Language",
		"Category:Economy", "Category:Society",

		// Additional 20
		"Category:Education", "Category:Law", "Category:Crime",
		"Category:Military", "Category:Transportation", "Category:Industry",
		"Category:Agriculture", "Category:Culture", "Category:Mass media",
		"Category:Fashion", "Category:Tourism", "Category:Games",
		"Category:Hobbies", "Category:Folklore", "Category:Architecture",
		"Category:Engineering", "Category:Space", "Category:Psychology",
		"Category:Mythology", "Category:Photography",
	}

	fmt.Printf("Translating roots to '%s'...\n", *langFlag)

	localizedRoots, err := TranslateCategories(englishCategories, *langFlag)
	if err != nil {
		fmt.Printf("Error fetching translations: %v\n", err)
		os.Exit(1)
	}

	fmt.Println("\n--- Resulting Root Map ---")
	for enTitle, targetTitle := range localizedRoots {
		fmt.Printf("\"%s\": \"%s\"\n", enTitle, targetTitle)
	}
}
