package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"regexp"
)

type RootCategory struct {
	ID         int    `json:"id"`
	EnTitle    string `json:"en"`
	LocalTitle string `json:"local"`
}

func main() {
	lang := flag.String("lang", "en", "Wikipedia language code")
	dateFlag := flag.String("date", "latest", "Dump date")
	tolerance := flag.Int("tolerance", 1, "Max depth diff")
	verbose := flag.Bool("verbose", false, "Enable verbose logging")
	flag.Parse()

	outDir := fmt.Sprintf("./graphs/%s/%s", *lang, *dateFlag)
	baseURL := fmt.Sprintf("https://dumps.wikimedia.org/%swiki/%s/%swiki-%s", *lang, *dateFlag, *lang, *dateFlag)

	fmt.Println("1. Loading Target Roots...")
	var roots []RootCategory
	rootData, _ := os.ReadFile(outDir + "/translated_roots.json")
	json.Unmarshal(rootData, &roots)

	fmt.Println("2. Extracting Child IDs (Namespace 14 Pages)...")
	pageIdToTitle := parseCategoryPages(baseURL+"-page.sql.gz", *verbose)
	
	fmt.Println("3. Extracting Parent IDs (LinkTarget Table)...")
	ltIdToTitle, titleToLtId := parseLinkTargets(baseURL+"-linktarget.sql.gz", *verbose)

	fmt.Println("4. Building directed subcategory graph...")
	parentToChildren := parseSubcats(baseURL+"-categorylinks.sql.gz", pageIdToTitle, ltIdToTitle, *verbose)

	fmt.Printf("5. Propagating Root IDs (Competitive BFS with tolerance=%d)...\n", *tolerance)
	resolutionMapTitle := buildCompetitiveDAG(roots, parentToChildren, *tolerance)

	// Save map using the raw lt_id to make Phase 3 match correctly
	resolutionMapID := make(map[string][]int)
	for title, rootIDs := range resolutionMapTitle {
		if ltID, exists := titleToLtId[title]; exists {
			resolutionMapID[strconv.Itoa(ltID)] = rootIDs
		}
	}

	fmt.Printf("Mapped %d unique categories to roots. Saving resolution map...\n", len(resolutionMapID))
	saveJSON(fmt.Sprintf("%s/category_resolution.json", outDir), resolutionMapID)
}

func getStream(url string) io.ReadCloser {
	req, _ := http.NewRequest("GET", url, nil)
	req.Header.Set("User-Agent", "WikiGraphBuilder/11.0")
	res, _ := http.DefaultClient.Do(req)
	if res.StatusCode != 200 { 
		fmt.Printf("Failed to pull stream from %s\n", url)
		os.Exit(1) 
	}
	gzipStream, _ := gzip.NewReader(res.Body)
	return gzipStream
}

func extractDigits(b []byte) int {
	var res int
	found := false
	for _, char := range b {
		if char >= '0' && char <= '9' {
			res = res*10 + int(char-'0')
			found = true
		} else if found {
			break
		}
	}
	return res
}

func parseCategoryPages(url string, verbose bool) map[int]string {
	stream := getStream(url)
	defer stream.Close()
	idToTitle := make(map[int]string)
	scanner := bufio.NewScanner(stream)
	scanner.Buffer(make([]byte, 1024*1024*4), 1024*1024*4)
	re := regexp.MustCompile(`(?s)\((\d+),14,'((?:[^'\\]|\\.)*)'`)
	for scanner.Scan() {
		line := scanner.Bytes()
		if !bytes.HasPrefix(line, []byte("INSERT INTO")) { continue }
		for _, m := range re.FindAllSubmatch(line, -1) {
			id, _ := strconv.Atoi(string(m[1]))
			idToTitle[id] = string(m[2])
		}
	}
	fmt.Printf("   -> Found %d child category pages\n", len(idToTitle))
	return idToTitle
}

func parseLinkTargets(url string, verbose bool) (map[int]string, map[string]int) {
	stream := getStream(url)
	defer stream.Close()
	ltIdToTitle := make(map[int]string)
	titleToLtId := make(map[string]int)
	scanner := bufio.NewScanner(stream)
	scanner.Buffer(make([]byte, 1024*1024*4), 1024*1024*4)
	
	// Namespace 14 guarantees we only load category link targets
	re := regexp.MustCompile(`(?s)\((\d+),14,'((?:[^'\\]|\\.)*)'`)
	for scanner.Scan() {
		line := scanner.Bytes()
		if !bytes.HasPrefix(line, []byte("INSERT INTO")) { continue }
		for _, m := range re.FindAllSubmatch(line, -1) {
			id, _ := strconv.Atoi(string(m[1]))
			title := string(m[2])
			ltIdToTitle[id] = title
			titleToLtId[title] = id
		}
	}
	fmt.Printf("   -> Found %d parent category link targets\n", len(ltIdToTitle))
	return ltIdToTitle, titleToLtId
}

func parseSubcats(url string, pageIdToTitle map[int]string, ltIdToTitle map[int]string, verbose bool) map[string][]string {
	stream := getStream(url)
	defer stream.Close()
	parentToChildren := make(map[string][]string)
	scanner := bufio.NewScanner(stream)
	buf := make([]byte, 1024*1024*64) 
	scanner.Buffer(buf, len(buf))
	
	edgeCount := 0
	failedLogs := 0

	for scanner.Scan() {
		line := scanner.Bytes()
		if !bytes.HasPrefix(line, []byte("INSERT INTO")) { continue }
		
		idx := bytes.Index(line, []byte(" VALUES "))
		if idx == -1 { continue }
		tupleData := line[idx+8:]

		inString := false
		escaped := false
		tupleStart := 0
		
		for i := 0; i < len(tupleData); i++ {
			c := tupleData[i]
			if escaped { escaped = false; continue }
			if c == '\\' { escaped = true; continue }
			if c == '\'' { inString = !inString; continue }
			
			if !inString && c == ')' && i+2 < len(tupleData) && tupleData[i+1] == ',' && tupleData[i+2] == '(' {
				tuple := tupleData[tupleStart:i]
				if bytes.Contains(tuple, []byte("'subcat'")) {
					processTupleSubcat(tuple, pageIdToTitle, ltIdToTitle, parentToChildren, &edgeCount, verbose, &failedLogs)
				}
				tupleStart = i + 3
				i += 2
			}
		}
		
		if tupleStart < len(tupleData) {
			tuple := tupleData[tupleStart:]
			if bytes.Contains(tuple, []byte("'subcat'")) {
				processTupleSubcat(tuple, pageIdToTitle, ltIdToTitle, parentToChildren, &edgeCount, verbose, &failedLogs)
			}
		}
	}
	fmt.Printf("   -> Extracted %d subcategory edges\n", edgeCount)
	return parentToChildren
}

func processTupleSubcat(tuple []byte, pageIdToTitle map[int]string, ltIdToTitle map[int]string, parentToChildren map[string][]string, edgeCount *int, verbose bool, failedLogs *int) {
	tuple = bytes.TrimPrefix(tuple, []byte("("))
	tuple = bytes.TrimSuffix(tuple, []byte(");"))
	tuple = bytes.TrimSuffix(tuple, []byte(")"))

	firstComma := bytes.IndexByte(tuple, ',')
	if firstComma == -1 { return }
	childId := extractDigits(tuple[:firstComma])
	
	lastComma := bytes.LastIndexByte(tuple, ',')
	if lastComma == -1 || lastComma == firstComma { return }
	parentId := extractDigits(tuple[lastComma+1:])
	
	if childId != 0 && parentId != 0 {
		childTitle, cExists := pageIdToTitle[childId]
		
		// Map lookup is now accurately querying the LinkTarget dictionary
		parentTitle, pExists := ltIdToTitle[parentId] 
		
		if cExists && pExists {
			parentToChildren[parentTitle] = append(parentToChildren[parentTitle], childTitle)
			*edgeCount++
		} else if verbose && *failedLogs < 10 {
			fmt.Printf("\n   [VERBOSE-MISSING-MAP] Found IDs: Child(page)=%d, Parent(lt)=%d. Map Lookup: (cExists=%v, pExists=%v)\n", childId, parentId, cExists, pExists)
			*failedLogs++
		}
	}
}

func buildCompetitiveDAG(roots []RootCategory, p2c map[string][]string, tolerance int) map[string][]int {
	catToRootDepths := make(map[string]map[int]int)
	for _, root := range roots {
		queue := []struct{ title string; depth int }{{root.LocalTitle, 0}}
		visited := make(map[string]bool)
		visited[root.LocalTitle] = true

		for len(queue) > 0 {
			curr := queue[0]
			queue = queue[1:]

			if catToRootDepths[curr.title] == nil { catToRootDepths[curr.title] = make(map[int]int) }
			catToRootDepths[curr.title][root.ID] = curr.depth

			for _, child := range p2c[curr.title] {
				if !visited[child] {
					visited[child] = true
					queue = append(queue, struct{ title string; depth int }{child, curr.depth + 1})
				}
			}
		}
	}

	resolution := make(map[string][]int)
	for cat, rootDepths := range catToRootDepths {
		minDepth := 999999
		for _, depth := range rootDepths { if depth < minDepth { minDepth = depth } }
		var winningRoots []int
		for rootID, depth := range rootDepths {
			if depth <= minDepth + tolerance { winningRoots = append(winningRoots, rootID) }
		}
		resolution[cat] = winningRoots
	}
	return resolution
}

func saveJSON(path string, data interface{}) {
	file, _ := os.Create(path)
	defer file.Close()
	json.NewEncoder(file).Encode(data)
}
