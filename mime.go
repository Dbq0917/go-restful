package restful

import (
	"strconv"
	"strings"
)

type mime struct {
	media   string
	quality float64
}

// insertMime adds a mime to a list and keeps it sorted by quality.
func insertMime(l []mime, e mime) []mime {
	for i, each := range l {
		// if current mime has lower quality then insert before
		if e.quality > each.quality {
			left := append([]mime{}, l[0:i]...)
			return append(append(left, e), l[i:]...)
		}
	}
	return append(l, e)
}

const qFactorWeightingKey = "q"

// sortedMimes returns a list of mime sorted (desc) by its specified quality.
// e.g. text/html,application/xhtml+xml,application/xml;q=0.9,image/webp,image/apng,*/*;q=0.8,application/signed-exchange;v=b3
func sortedMimes(accept string) (sorted []mime) {
	for _, each := range strings.Split(accept, ",") {
		parts := strings.Split(each, ";")
		media := strings.TrimSpace(parts[0])
		if len(media) == 0 {
			continue
		}
		quality := 1.0
		for _, parameter := range parts[1:] {
			qAndWeight := strings.SplitN(parameter, "=", 2)
			if len(qAndWeight) != 2 || strings.TrimSpace(qAndWeight[0]) != qFactorWeightingKey {
				continue
			}
			f, err := strconv.ParseFloat(strings.TrimSpace(qAndWeight[1]), 64)
			if err != nil {
				traceLogger.Printf("unable to parse quality in %s, %v", each, err)
				continue
			}
			quality = f
		}
		sorted = insertMime(sorted, mime{media, quality})
	}
	return
}

// mediaTypeOf returns the media type without any parameters.
func mediaTypeOf(value string) string {
	if index := strings.Index(value, ";"); index != -1 {
		value = value[:index]
	}
	return strings.TrimSpace(value)
}

// mediaRangeSpecificity returns how specifically an accepted media range matches
// a produced media type. Exact matches are more specific than type wildcards,
// which are more specific than */*. A negative result means no match.
func mediaRangeSpecificity(mediaRange, producedType string) int {
	accepted := mediaTypeOf(mediaRange)
	produced := mediaTypeOf(producedType)
	if len(accepted) == 0 || len(produced) == 0 {
		return -1
	}
	if accepted == "*/*" {
		return 0
	}
	if produced == "*/*" {
		if strings.HasSuffix(accepted, "/*") {
			return 1
		}
		return 2
	}
	if accepted == produced {
		return 2
	}
	if strings.HasSuffix(accepted, "/*") && strings.HasPrefix(produced, strings.TrimSuffix(accepted, "*")) {
		return 1
	}
	if strings.HasSuffix(produced, "/*") && strings.HasPrefix(accepted, strings.TrimSuffix(produced, "*")) {
		return 2
	}
	return -1
}

// bestAcceptForProduce returns the most specific accepted media range for a
// produced media type. For equally specific ranges, the highest quality wins.
func bestAcceptForProduce(accepted []mime, producedType string) (mime, bool) {
	bestSpecificity := -1
	var best mime
	for _, each := range accepted {
		specificity := mediaRangeSpecificity(each.media, producedType)
		if specificity < 0 {
			continue
		}
		if specificity > bestSpecificity || (specificity == bestSpecificity && each.quality > best.quality) {
			bestSpecificity = specificity
			best = each
		}
	}
	return best, bestSpecificity >= 0
}

type mimeMatch struct {
	produce string
	media   string
	quality float64
}

// bestMimeMatch selects the produced media type with the highest accepted
// quality. A quality of zero is not acceptable. Ties keep the first produced
// type, preserving the old behavior for requests without quality factors.
func bestMimeMatch(produces []string, accept string) (mimeMatch, bool) {
	accepted := sortedMimes(accept)
	var best mimeMatch
	found := false
	for _, produce := range produces {
		match, ok := bestAcceptForProduce(accepted, produce)
		if !ok || match.quality <= 0 {
			continue
		}
		if !found || match.quality > best.quality {
			media := mediaTypeOf(produce)
			if (media == "*/*" || strings.HasSuffix(media, "/*")) && !strings.Contains(match.media, "*") {
				media = mediaTypeOf(match.media)
			}
			best = mimeMatch{produce: produce, media: media, quality: match.quality}
			found = true
		}
	}
	return best, found
}

// hasRejectedMimeMatch reports whether the most specific match for a produced
// media type has quality zero, which explicitly rejects that representation.
func hasRejectedMimeMatch(produces []string, accept string) bool {
	accepted := sortedMimes(accept)
	for _, produce := range produces {
		match, ok := bestAcceptForProduce(accepted, produce)
		if ok && match.quality <= 0 {
			return true
		}
	}
	return false
}
