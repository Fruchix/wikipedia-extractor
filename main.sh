#!/usr/bin/env bash

# ==========================================
# Configuration Defaults
# ==========================================
LANG_CODE="fr"
DUMP_DATE="latest"
DRIFT_TOLERANCE="1"
VERBOSE_FLAG=""
WITHOUT_CATEGORIES="false"

# Parse flags
while [[ "$#" -gt 0 ]]; do
    case $1 in
        --lang) LANG_CODE="$2"; shift ;;
        --date) DUMP_DATE="$2"; shift ;;
        --tolerance) DRIFT_TOLERANCE="$2"; shift ;;
        --verbose) VERBOSE_FLAG="--verbose" ;;
        --without-categories) WITHOUT_CATEGORIES="true" ;;
        *) echo "Unknown parameter passed: $1"; exit 1 ;;
    esac
    shift
done

format_time() {
    local T=$1
    printf "%02d:%02d:%02d" $((T/3600)) $(((T%3600)/60)) $((T%60))
}

TOTAL_START=$SECONDS

# ==========================================
# Phase 0: Resolve Date
# ==========================================
if [ "$DUMP_DATE" = "latest" ]; then
    echo ">>> [0/3] Resolving latest dump date for ${LANG_CODE}wiki..."
    RESOLVED_DATE=$(curl -s "https://dumps.wikimedia.org/${LANG_CODE}wiki/latest/${LANG_CODE}wiki-latest-md5sums.txt" | grep -oE "${LANG_CODE}wiki-[0-9]{8}-" | head -n 1 | cut -d'-' -f 2)

    if [ -z "$RESOLVED_DATE" ]; then
        echo "Error: Could not resolve latest date."
        exit 1
    fi
    DUMP_DATE=$RESOLVED_DATE
    echo "Resolved 'latest' to: $DUMP_DATE"
else
    echo ">>> [0/3] Using explicitly provided dump date: $DUMP_DATE"
fi

OUTPUT_DIR="./graphs/$LANG_CODE/$DUMP_DATE"
mkdir -p "$OUTPUT_DIR"

if [ "$WITHOUT_CATEGORIES" = "false" ]; then
    # ==========================================
    # Phase 1: Translate Categories
    # ==========================================
    echo ""
    if [ -f "$OUTPUT_DIR/translated_roots.json" ]; then
        echo ">>> [1/3] translated_roots.json already exists. Skipping Phase 1..."
    else
        echo ">>> [1/3] Translating Target Categories..."
        STEP_START=$SECONDS

        go run translate_categories.go --lang="$LANG_CODE" --date="$DUMP_DATE"
        if [ $? -ne 0 ]; then exit 1; fi

        STEP_DUR=$((SECONDS - STEP_START))
        echo ">>> Phase 1 completed in $(format_time $STEP_DUR)"
    fi

    # ==========================================
    # Phase 2: Build Taxonomy DAG
    # ==========================================
    echo ""
    if [ -f "$OUTPUT_DIR/category_resolution.json" ]; then
        echo ">>> [2/3] category_resolution.json already exists. Skipping Phase 2..."
    else
        echo ">>> [2/3] Extracting Taxonomy DAG (Competitive Mapping)..."
        STEP_START=$SECONDS

        go run extract_categories.go --lang="$LANG_CODE" --date="$DUMP_DATE" --tolerance="$DRIFT_TOLERANCE" $VERBOSE_FLAG
        if [ $? -ne 0 ]; then exit 1; fi

        STEP_DUR=$((SECONDS - STEP_START))
        echo ">>> Phase 2 completed in $(format_time $STEP_DUR)"
    fi
else
    echo ""
    echo ">>> [--without-categories] Skipping Phase 1 (Translation) & Phase 2 (Taxonomy Extraction)..."
fi

# ==========================================
# Phase 3: Build Final Graph
# ==========================================
echo ""
echo ">>> [3/3] Building Main Article Graph..."
STEP_START=$SECONDS

go run build.go --lang="$LANG_CODE" --date="$DUMP_DATE"
if [ $? -ne 0 ]; then exit 1; fi

STEP_DUR=$((SECONDS - STEP_START))
echo ">>> Phase 3 completed in $(format_time $STEP_DUR)"

# ==========================================
# Summary
# ==========================================
TOTAL_DUR=$((SECONDS - TOTAL_START))
echo "=========================================="
echo " Pipeline fully completed!"
echo " Total Execution Time: $(format_time $TOTAL_DUR)"
echo "=========================================="
