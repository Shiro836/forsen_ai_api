package memory

import (
	"regexp"
	"strings"
	"time"
	"unicode"

	"app/pkg/artfilter"
)

const copypastaDedupWindow = 90 * time.Minute

var (
	binaryByteRe     = regexp.MustCompile(`\b[01]{7,8}\b`)
	hexSpacedBytesRe = regexp.MustCompile(`(?i)\b(?:0x)?[0-9a-f]{2}(?:\s+(?:0x)?[0-9a-f]{2}){3,}\b`)
	hexLongTokenRe   = regexp.MustCompile(`(?i)\b(?:0x)?[0-9a-f]{12,}\b`)

	ttsBraceTagRe    = regexp.MustCompile(`\{[^{}]{1,40}\}`)
	sfxNumBracketRe  = regexp.MustCompile(`\[\d{1,5}\]`)
	imageSlotTokenRe = regexp.MustCompile(`(?i)\bimage_\d+\b`)
)

// IsBinaryOrHex reports whether s looks like an encoded binary/hex hijack payload.
func IsBinaryOrHex(s string) bool {
	t := strings.TrimSpace(s)
	if t == "" {
		return false
	}
	if len(binaryByteRe.FindAllStringIndex(t, 4)) >= 3 {
		return true
	}
	var nonWS, binChars int
	for _, r := range t {
		if unicode.IsSpace(r) {
			continue
		}
		nonWS++
		if r == '0' || r == '1' {
			binChars++
		}
	}
	if nonWS >= 8 && float64(binChars)/float64(nonWS) >= 0.55 {
		return true
	}
	if hexSpacedBytesRe.MatchString(t) {
		return true
	}
	for _, tok := range hexLongTokenRe.FindAllString(t, -1) {
		stripped := strings.TrimPrefix(strings.ToLower(tok), "0x")
		hasDigit, hasAlpha := false, false
		for _, r := range stripped {
			if r >= '0' && r <= '9' {
				hasDigit = true
			} else if r >= 'a' && r <= 'f' {
				hasAlpha = true
			}
		}
		if (hasDigit && hasAlpha) || len(stripped) >= 16 {
			return true
		}
	}
	return false
}

// SanitizeForMemory strips transport syntax (TTS filter/SFX tags and image
// slot placeholders), collapses character art into "(ascii art)", and trims
// extreme single-character runs (>= 6 identical runes -> 3 copies).
func SanitizeForMemory(s string) string {
	if s == "" {
		return ""
	}
	s = artfilter.Detect(s).Mask(s, "(ascii art)")
	s = ttsBraceTagRe.ReplaceAllString(s, " ")
	s = sfxNumBracketRe.ReplaceAllString(s, " ")
	s = imageSlotTokenRe.ReplaceAllString(s, " ")
	s = collapseCharRuns(s)
	return collapseWS(strings.TrimSpace(s))
}

func stripLeadingSpeakerPrefix(s, cardName string) string {
	t := strings.TrimSpace(s)
	if t == "" || cardName == "" {
		return t
	}
	cn := strings.TrimSpace(cardName)
	if len(t) > len(cn)+1 && strings.EqualFold(t[:len(cn)], cn) && t[len(cn)] == ':' {
		rest := strings.TrimSpace(t[len(cn)+1:])
		if rest != "" {
			return rest
		}
	}
	return t
}

func collapseCharRuns(s string) string {
	runes := []rune(s)
	if len(runes) < 6 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(runes); {
		j := i + 1
		for j < len(runes) && runes[j] == runes[i] {
			j++
		}
		n := j - i
		if n >= 6 {
			n = 3
		}
		for k := 0; k < n; k++ {
			b.WriteRune(runes[i])
		}
		i = j
	}
	return b.String()
}

// IsDegenerateSpam reports whether s is a repetitive token flood, pure
// character art, punctuation flood, or single-character spam loop.
func IsDegenerateSpam(s string) bool {
	masked := strings.TrimSpace(artfilter.Detect(s).Mask(s, "(ascii art)"))
	if masked == "" {
		return false
	}

	if strings.Contains(masked, "(ascii art)") {
		rem := strings.ReplaceAll(masked, "(ascii art)", "")
		if NormalizeForDedup(rem) == "" {
			return true
		}
	}

	var totalRunes, nonSpace, alnum, maxRuneCount int
	runeCounts := make(map[rune]int)
	for _, r := range masked {
		totalRunes++
		if unicode.IsSpace(r) {
			continue
		}
		nonSpace++
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			alnum++
		}
		lr := unicode.ToLower(r)
		runeCounts[lr]++
		if runeCounts[lr] > maxRuneCount {
			maxRuneCount = runeCounts[lr]
		}
	}
	if totalRunes >= 12 && nonSpace > 0 && float64(alnum)/float64(nonSpace) < 0.15 {
		return true
	}
	if nonSpace >= 10 && float64(maxRuneCount)/float64(nonSpace) >= 0.80 {
		return true
	}

	rawFields := strings.Fields(masked)
	if len(rawFields) >= 6 {
		singleCount := 0
		singleFreq := make(map[string]int, len(rawFields))
		maxSingle := 0
		for _, tok := range rawFields {
			if len([]rune(tok)) == 1 {
				singleCount++
				lt := strings.ToLower(tok)
				singleFreq[lt]++
				if singleFreq[lt] > maxSingle {
					maxSingle = singleFreq[lt]
				}
			}
		}
		if float64(singleCount)/float64(len(rawFields)) >= 0.80 && maxSingle >= 3 {
			return true
		}
	}

	fields := strings.Fields(NormalizeForDedup(masked))
	if len(fields) < 6 {
		return false
	}
	counts := make(map[string]int, len(fields))
	maxFreq := 0
	for _, f := range fields {
		counts[f]++
		if counts[f] > maxFreq {
			maxFreq = counts[f]
		}
	}
	ratio := float64(maxFreq) / float64(len(fields))
	if ratio >= 0.70 {
		return true
	}
	if len(fields) >= 12 && (len(counts) <= 2 || (ratio >= 0.65 && len(counts) <= 3)) {
		return true
	}
	return false
}

// IsCopypastaDuplicate reports whether userText duplicates any recent channel
// episode within 90 minutes (exact normalized match or word Jaccard >= 0.72).
func IsCopypastaDuplicate(now time.Time, userText string, recent []Episode) bool {
	normU := NormalizeForDedup(userText)
	if normU == "" {
		return false
	}
	words := strings.Fields(normU)

	checked := 0
	for _, prev := range recent {
		if checked >= 30 {
			break
		}
		if !now.IsZero() && !prev.CreatedAt.IsZero() && now.Sub(prev.CreatedAt) > copypastaDedupWindow {
			continue
		}
		checked++
		prevText := prev.UserMsg
		if prevText == "" {
			prevText = prev.FilteredUserMsg
		}
		prevNorm := NormalizeForDedup(prevText)
		if prevNorm == "" {
			continue
		}
		if normU == prevNorm {
			return true
		}
		if len(words) >= 6 && JaccardWords(userText, prevText) >= 0.72 {
			return true
		}
	}
	return false
}

// NormalizeForDedup lowercases letters and digits and strips punctuation.
func NormalizeForDedup(s string) string {
	clean := strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsSpace(r) {
			return unicode.ToLower(r)
		}
		return ' '
	}, s)
	return strings.Join(strings.Fields(clean), " ")
}

// JaccardWords computes the Jaccard similarity over normalized words longer
// than 2 runes.
func JaccardWords(a, b string) float64 {
	sa, sb := wordSet(a), wordSet(b)
	if len(sa) == 0 || len(sb) == 0 {
		return 0
	}
	inter := 0
	for w := range sa {
		if _, ok := sb[w]; ok {
			inter++
		}
	}
	union := len(sa) + len(sb) - inter
	if union == 0 {
		return 0
	}
	return float64(inter) / float64(union)
}

func wordSet(s string) map[string]struct{} {
	out := make(map[string]struct{})
	for _, f := range strings.Fields(NormalizeForDedup(s)) {
		if len([]rune(f)) > 2 {
			out[f] = struct{}{}
		}
	}
	return out
}

func normKey(s string) string {
	return strings.ToLower(strings.TrimSpace(s))
}

func collapseWS(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func truncateChars(s string, maxChars int) string {
	runes := []rune(s)
	if len(runes) <= maxChars {
		return s
	}
	if maxChars <= 3 {
		return string(runes[:maxChars])
	}
	return string(runes[:maxChars-3]) + "..."
}

func cleanRecord(req RecordRequest) (userMsg, aiReply, filteredUser, filteredAI, imageDesc string, ok bool) {
	rawUser := collapseWS(strings.TrimSpace(req.UserMsg))
	rawAI := collapseWS(strings.TrimSpace(req.AIReply))
	rawFilteredUser := collapseWS(strings.TrimSpace(req.FilteredUserMsg))
	rawFilteredAI := collapseWS(strings.TrimSpace(req.FilteredAIReply))
	imageDesc = collapseWS(strings.TrimSpace(req.ImageDesc))

	if rawUser == "" {
		rawUser = rawFilteredUser
	}
	if rawAI == "" {
		rawAI = rawFilteredAI
	}
	if rawUser == "" && rawAI == "" {
		return "", "", "", "", "", false
	}
	if IsBinaryOrHex(rawUser) || IsBinaryOrHex(rawAI) {
		return "", "", "", "", "", false
	}
	// Check spam before char-run collapsing so floods like "kkkkkk..." or ".... ...." are rejected.
	if IsDegenerateSpam(rawUser) || IsDegenerateSpam(rawAI) {
		return "", "", "", "", "", false
	}

	userMsg = stripLeadingSpeakerPrefix(SanitizeForMemory(rawUser), req.CardName)
	aiReply = stripLeadingSpeakerPrefix(SanitizeForMemory(rawAI), req.CardName)
	filteredUser = stripLeadingSpeakerPrefix(SanitizeForMemory(rawFilteredUser), req.CardName)
	filteredAI = stripLeadingSpeakerPrefix(SanitizeForMemory(rawFilteredAI), req.CardName)

	if userMsg == "" && aiReply == "" {
		return "", "", "", "", "", false
	}
	if IsDegenerateSpam(userMsg) || IsDegenerateSpam(aiReply) {
		return "", "", "", "", "", false
	}
	return userMsg, aiReply, filteredUser, filteredAI, imageDesc, true
}
