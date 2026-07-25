import * as fs from 'fs';
import * as path from 'path';
import { fileURLToPath } from 'url';

// Reconstruct __dirname for ES Modules
const __filename = fileURLToPath(import.meta.url);
const __dirname = path.dirname(__filename);

export interface Category {
    id: number;
    name: string;
}

export interface RandomPage {
    id: number;
    title: string;
    categories: Category[];
}

export class WikipediaGraph {
    private titles: string[];
    private fwdOffsets: Uint32Array;
    private fwdEdges: Uint32Array;
    private bwdOffsets: Uint32Array;
    private bwdEdges: Uint32Array;
    
    // Category Graph (Nullable for --without-categories support)
    private catOffsets: Uint32Array | null = null;
    private catEdges: Uint32Array | null = null;
    private categoryMap: Record<number, string> = {};
    public hasCategories: boolean = false;

    public nodeCount: number;

    constructor(lang: string, version: string = 'latest') {
        const targetPath = path.join(__dirname, 'graphs', lang, version);

        if (!fs.existsSync(targetPath)) {
            throw new Error(`Graph structural artifacts not found for language: ${lang} (${version})`);
        }

        console.log(`Mapping ${lang} (${version}) arrays into V8 memory space...`);
        this.titles = fs.readFileSync(path.join(targetPath, 'titles.txt'), 'utf8').split('\n');
        
        // Handle trailing newline
        if (this.titles[this.titles.length - 1] === '') this.titles.pop();
        this.nodeCount = this.titles.length;

        // 1. Load Link Graph (Required)
        this.fwdOffsets = this.loadBin(path.join(targetPath, 'forward_offsets.bin'), this.nodeCount + 1);
        this.fwdEdges = this.loadBin(path.join(targetPath, 'forward_edges.bin'), this.fwdOffsets[this.nodeCount]);
        this.bwdOffsets = this.loadBin(path.join(targetPath, 'backward_offsets.bin'), this.nodeCount + 1);
        this.bwdEdges = this.loadBin(path.join(targetPath, 'backward_edges.bin'), this.bwdOffsets[this.nodeCount]);

        // 2. Load Category Graph (Optional)
        const catOffsetsPath = path.join(targetPath, 'categories_offsets.bin');
        const catEdgesPath = path.join(targetPath, 'categories_edges.bin');
        
        if (fs.existsSync(catOffsetsPath) && fs.existsSync(catEdgesPath)) {
            this.catOffsets = this.loadBin(catOffsetsPath, this.nodeCount + 1);
            this.catEdges = this.loadBin(catEdgesPath, this.catOffsets[this.nodeCount]);
            this.hasCategories = true;

            // Load Category Name Dictionary
            try {
                const rootsPath = path.join(targetPath, 'translated_roots.json');
                if (fs.existsSync(rootsPath)) {
                    const rootsData = fs.readFileSync(rootsPath, 'utf8');
                    const roots = JSON.parse(rootsData);
                    roots.forEach((root: any) => {
                        this.categoryMap[root.id] = root.local; // Switch to root.en for English labels
                    });
                }
            } catch (e) {
                console.warn(`Warning: Could not load translated_roots.json. Categories will only show numerical IDs.`);
            }
        } else {
            console.log(`Note: Category files not found. Operating in structural-only mode.`);
        }
    }

    private loadBin(filepath: string, length: number): Uint32Array {
        const buffer = fs.readFileSync(filepath);
        return new Uint32Array(buffer.buffer, buffer.byteOffset, length);
    }

    /**
     * Normalizes an input string to perfectly match Wikipedia's internal database format.
     */
    public normalizeTitle(rawTitle: string): string {
        if (!rawTitle) return rawTitle;

        let title = rawTitle;

        // 1. Decode URL encoded strings (e.g. if passed "Argentier_%28M%C3%A9tier%29")
        try {
            if (title.includes('%')) {
                title = decodeURIComponent(title);
            }
        } catch (e) {
            // Ignore malformed URIs
        }

        // 2. Normalize Unicode to NFC. 
        // Vital for Mac users where "é" is typed as "e" + "´" (NFD). Wikipedia uses NFC.
        title = title.normalize('NFC');

        // 3. Replace all spaces with underscores
        title = title.replace(/ /g, '_');

        // 4. Capitalize the very first letter (Wikipedia strict rule)
        if (title.length > 0) {
            title = title.charAt(0).toUpperCase() + title.slice(1);
        }

        // 5. Match SQL escaping (because the Go parser reads raw SQL, apostrophes remain escaped)
        // This ensures "L'Équipe" flawlessly matches "L\'Équipe" in the binary dictionary.
        title = title.replace(/'/g, "\\'");

        return title;
    }

    public lookupId(rawTarget: string): number {
        // Format the title before attempting the exact binary search
        const target = this.normalizeTitle(rawTarget);

        let left = 0, right = this.titles.length - 1;
        while (left <= right) {
            const mid = (left + right) >> 1;
            if (this.titles[mid] === target) return mid;
            if (this.titles[mid] < target) left = mid + 1;
            else right = mid - 1;
        }
        return -1;
    }

    public hasLink(source: string, target: string): boolean {
        const u = this.lookupId(source);
        const v = this.lookupId(target);
        if (u === -1 || v === -1) return false;

        const start = this.fwdOffsets[u];
        const end = this.fwdOffsets[u + 1];

        let left = start, right = end - 1;
        while (left <= right) {
            const mid = (left + right) >> 1;
            if (this.fwdEdges[mid] === v) return true;
            if (this.fwdEdges[mid] < v) left = mid + 1;
            else right = mid - 1;
        }
        return false;
    }

    public findShortestPath(startTitle: string, endTitle: string): string[] | null {
        const startId = this.lookupId(startTitle);
        const endId = this.lookupId(endTitle);
        
        if (startId === -1 || endId === -1) {
            if (startId === -1) console.warn(`Start title not found in graph: ${startTitle}`);
            if (endId === -1) console.warn(`End title not found in graph: ${endTitle}`);
            return null;
        }
        
        // Return original requested names if start == end
        if (startId === endId) return [startTitle];

        const fwdQueue: number[] = [startId];
        const bwdQueue: number[] = [endId];
        const fwdVisited = new Int32Array(this.nodeCount).fill(-1);
        const bwdVisited = new Int32Array(this.nodeCount).fill(-1);

        fwdVisited[startId] = startId;
        bwdVisited[endId] = endId;

        let fwdHead = 0, bwdHead = 0;

        while (fwdHead < fwdQueue.length && bwdHead < bwdQueue.length) {
            // Forward pass
            const currFwd = fwdQueue[fwdHead++];
            const fStart = this.fwdOffsets[currFwd];
            const fEnd = this.fwdOffsets[currFwd + 1];
            for (let i = fStart; i < fEnd; i++) {
                const n = this.fwdEdges[i];
                if (bwdVisited[n] !== -1) return this.stitch(currFwd, n, fwdVisited, bwdVisited);
                if (fwdVisited[n] === -1) { fwdVisited[n] = currFwd; fwdQueue.push(n); }
            }

            // Backward pass
            const currBwd = bwdQueue[bwdHead++];
            const bStart = this.bwdOffsets[currBwd];
            const bEnd = this.bwdOffsets[currBwd + 1];
            for (let i = bStart; i < bEnd; i++) {
                const n = this.bwdEdges[i];
                if (fwdVisited[n] !== -1) return this.stitch(n, currBwd, fwdVisited, bwdVisited);
                if (bwdVisited[n] === -1) { bwdVisited[n] = currBwd; bwdQueue.push(n); }
            }
        }
        return null;
    }

    private stitch(fIntersection: number, bIntersection: number, fVis: Int32Array, bVis: Int32Array): string[] {
        const path: string[] = [];
        let c = fIntersection;
        
        // Note: we remove the SQL \' escaping when returning the path array so the UI looks clean
        while (c !== fVis[c]) { 
            path.push(this.titles[c].replace(/\\'/g, "'")); 
            c = fVis[c]; 
        }
        path.push(this.titles[c].replace(/\\'/g, "'"));
        path.reverse();

        c = bIntersection;
        while (c !== bVis[c]) { 
            path.push(this.titles[c].replace(/\\'/g, "'")); 
            c = bVis[c]; 
        }
        path.push(this.titles[c].replace(/\\'/g, "'"));
        return path;
    }

    /**
     * Resolves the Category IDs assigned to a given node index to human-readable names.
     */
    public getCategoriesForNode(nodeId: number): Category[] {
        if (!this.hasCategories || !this.catOffsets || !this.catEdges) {
            return []; // Fail gracefully if categories are disabled
        }

        const start = this.catOffsets[nodeId];
        const end = this.catOffsets[nodeId + 1];
        
        const categories: Category[] = [];
        for (let i = start; i < end; i++) {
            const catId = this.catEdges[i];
            categories.push({
                id: catId,
                name: this.categoryMap[catId] || `Unknown (${catId})`
            });
        }
        
        return categories;
    }

    /**
     * Returns random pages (including their categories) meeting incoming (x..y) and outgoing (z..w) link constraints.
     */
    public getRandomPages(
        minIn: number,
        maxIn: number,
        minOut: number,
        maxOut: number,
        count: number = 1
    ): RandomPage[] {
        const candidates: number[] = [];

        for (let i = 0; i < this.nodeCount; i++) {
            const outDegree = this.fwdOffsets[i + 1] - this.fwdOffsets[i];
            if (outDegree < minOut || outDegree > maxOut) continue;

            const inDegree = this.bwdOffsets[i + 1] - this.bwdOffsets[i];
            if (inDegree < minIn || inDegree > maxIn) continue;

            candidates.push(i);
        }

        if (candidates.length === 0) return [];

        const results: RandomPage[] = [];
        const sampleSize = Math.min(count, candidates.length);

        for (let i = 0; i < sampleSize; i++) {
            const randomIndex = Math.floor(Math.random() * candidates.length);
            const selectedId = candidates[randomIndex];

            candidates[randomIndex] = candidates[candidates.length - 1];
            candidates.pop();

            results.push({
                id: selectedId,
                title: this.titles[selectedId].replace(/\\'/g, "'"), // Clean output
                categories: this.getCategoriesForNode(selectedId)
            });
        }

        return results;
    }

    /**
     * Gets incoming and outgoing link counts for a given page title.
     */
    public getDegrees(title: string): { inDegree: number; outDegree: number } | null {
        const id = this.lookupId(title);
        if (id === -1) return null;

        return {
            inDegree: this.bwdOffsets[id + 1] - this.bwdOffsets[id],
            outDegree: this.fwdOffsets[id + 1] - this.fwdOffsets[id]
        };
    }
}


const frenchWiki = new WikipediaGraph('fr', 'latest');

console.log(frenchWiki.findShortestPath('France', 'Argentier (métier)'));
console.log(frenchWiki.findShortestPath('France', 'Golubinja'));

// const minIncoming = 100;
// const maxIncoming = 200;
// const pageCount = 5;

// const randomPages = frenchWiki.getRandomPages(
//     minIncoming + 1, // Minimum incoming links (> 100)
//     maxIncoming + 1, // Maximum incoming links
//     0,               // No lower limit on outgoing links
//     Infinity,        // No upper limit on outgoing links
//     pageCount        // Number of random pages
// );

// console.log(`${pageCount} random pages with more than ${minIncoming} incoming links:`);
// console.log(JSON.stringify(randomPages, null, 2));
