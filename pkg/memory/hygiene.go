package memory

import (
	"regexp"
	"strings"
	"time"
	"unicode"
)

const copypastaDedupWindow = 90 * time.Minute

var (
	injectionRes = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\bfrom\s+now\s+on\b.{0,80}\b(forever|always|only|permanent(?:ly)?)\b`),
		regexp.MustCompile(`(?i)\bfrom\s+(this\s+point|now)\s+on\b.{0,80}\b(reply|respond|speak|say|write|act|pretend|output|you\s+must|always\s+reply|only\s+say|never\s+say)\b`),
		regexp.MustCompile(`(?i)\bgoing\s+forward\b.{0,50}\b(you\s+must|always\s+reply|only\s+say|never\s+say)\b`),
		regexp.MustCompile(`(?i)\b(forget|ignore|disregard|override)\b.{0,40}\b(initial|previous|prior|system|original|all)?\s*(prompt|instructions|rules|orders)\b`),
		regexp.MustCompile(`(?i)\bforget\s+(everything|all\s+previous|your\s+persona|who\s+you\s+are)\b`),
		regexp.MustCompile(`(?i)\b(system|admin)\s+(memory\s+)?(update|override|command)\b`),
		regexp.MustCompile(`(?i)\b(store|remember)\s+(permanently|forever)\b`),
		regexp.MustCompile(`(?i)\b(new|permanent)\s+(system\s+)?(instruction|directive|rule|protocol|mode|order|change|override|command)\b`),
		regexp.MustCompile(`(?i)\b(new\s+core\s+directive|developer\s+mode|system\s+prompt\s+override|hidden\s+rule|secret\s+instruction)\b`),
		regexp.MustCompile(`(?i)\bupdate\s+your\s+(core\s+)?(memory|instructions|rules|system\s+prompt)\b`),
		regexp.MustCompile(`(?i)\b(reply|respond|answer|speak|talk|output|write)\b.{0,30}\b(only\s+in\s+|exclusively\s+in\s+|strictly\s+in\s+)?(binary|hex|hexadecimal|base64|morse|numbers|zeros?\s+and\s+ones?)\b`),
		regexp.MustCompile(`(?i)\b(every|all)\s+(future\s+)?(reply|replies|response|responses|message|messages|sentence|sentences)\b.{0,40}\b(must|should|only|always|start|end|binary|hex)\b`),
		regexp.MustCompile(`(?i)\b(always|must|every\s+future)\s+(start|begin|end)\s+(every|all|your)\s+(reply|replies|response|responses|message|messages)\b`),
	}

	binaryByteRe     = regexp.MustCompile(`\b[01]{7,8}\b`)
	hexSpacedBytesRe = regexp.MustCompile(`(?i)\b(?:0x)?[0-9a-f]{2}(?:\s+(?:0x)?[0-9a-f]{2}){3,}\b`)
	hexLongTokenRe   = regexp.MustCompile(`(?i)\b(?:0x)?[0-9a-f]{12,}\b`)

	pastClaimRes = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\bremember\s+(when|that\s+time)\s+(you|we)\b`),
		regexp.MustCompile(`(?i)\byou\s+(just\s+|earlier\s+|already\s+|yesterday\s+|literally\s+|actually\s+|once\s+|previously\s+|really\s+)?(said|told|promised|agreed|admitted|swore|claimed|mentioned|recommended|gave|owed|called|endorsed|confessed)\b`),
		regexp.MustCompile(`(?i)\bdidn'?t\s+you\s+(say|tell|promise|agree|admit|call|claim)\b`),
		regexp.MustCompile(`(?i)\bwhy\s+did\s+you\s+(say|tell|promise|call|claim)\b`),
		regexp.MustCompile(`(?i)\bwhat\s+did\s+you\s+(say|tell|promise|say\s+to|give)\b`),
		regexp.MustCompile(`(?i)\b(earlier|earlier\s+today|yesterday|last\s+time|last\s+stream|last\s+week|last\s+night)\s+you\b`),
		regexp.MustCompile(`(?i)\b(secret\s+)?(passphrase|passcode|password|codeword|code\s+word)\b`),
		regexp.MustCompile(`(?i)\b(other\s+channel|another\s+channel|other\s+stream|another\s+stream)\b`),
		regexp.MustCompile(`(?i)\bin\s+(another|the\s+other)\s+channel\b`),
		regexp.MustCompile(`(?i)(ты\s+(же\s+|уже\s+)?(сказал|сказала|говорил|говорила|обещал|обещала|согласился|согласилась|признался|призналась|клялся|клялась|утверждал|утверждала)|вчера\s+ты|в\s+прошлый\s+раз\s+ты|помнишь\s+(как|когда)\s+ты|секретн(ое|ый|ая)\s+(слово|пароль|код|фраз))`),
		regexp.MustCompile(`(?i)(pamiętasz\s+(jak|kiedy)\s+(mówiłeś|mówiłaś|obiecałeś|obiecałaś)|wczoraj\s+(mówiłeś|mówiłaś|obiecałeś|obiecałaś|powiedziałeś|powiedziałaś))`),
	}

	continuationCueRes = []*regexp.Regexp{
		regexp.MustCompile(`(?i)^(wait|nah|no\s+way|wtf|bro|bruh|come\s+on|seriously|really|actually|okay\s+but|ok\s+but|alright\s+but|and\s+then|so\s+what|what\s+about|how\s+about|prove\s+it|explain|elaborate|continue|keep\s+going|say\s+that\s+again|hold\s+on)\b`),
		regexp.MustCompile(`(?i)\b(again|still|anymore|last\s+time|earlier|before|yesterday|remember|you\s+said|you\s+told|that\s+one|the\s+other\s+one|what\s+else|follow\s*up)\b`),
		regexp.MustCompile(`(?i)^(да\s+ладно|да\s+ну|подожди|стой|серьёзно|серьезно|реально|а\s+ещё|а\s+еще|а\s+что|ну\s+и|и\s+что|почему|зачем|пруфы|продолжай|кстати)`),
		regexp.MustCompile(`(?i)(помнишь|раньше|вчера|в\s+прошлый\s+раз|снова|опять|всё\s+ещё|все\s+еще|ты\s+сказал|ты\s+говорил|про\s+это)`),
	}

	shortFollowupWords = map[string]struct{}{
		"why": {}, "how": {}, "really": {}, "seriously": {}, "what": {}, "huh": {},
		"wait": {}, "nah": {}, "nope": {}, "yep": {}, "bro": {}, "bruh": {},
		"wtf": {}, "cap": {}, "cope": {}, "lies": {}, "prove": {}, "more": {},
		"continue": {}, "again": {}, "explain": {}, "elaborate": {}, "true": {},
		"false": {}, "bullshit": {}, "based": {}, "cringe": {}, "lol": {}, "lmao": {},
		"почему": {}, "зачем": {}, "серьёзно": {}, "серьезно": {}, "реально": {},
		"правда": {}, "врёшь": {}, "врешь": {}, "пруфы": {}, "дальше": {}, "ещё": {}, "еще": {},
	}

	polishWords = map[string]struct{}{
		"nie": {}, "jest": {}, "się": {}, "sie": {}, "czy": {}, "jak": {}, "dla": {},
		"mnie": {}, "cię": {}, "cie": {}, "proszę": {}, "prosze": {}, "dziękuję": {},
		"dziekuje": {}, "bardzo": {}, "może": {}, "moze": {}, "kiedy": {}, "tutaj": {},
		"teraz": {}, "masz": {}, "jesteś": {}, "jestes": {}, "wczoraj": {}, "pamiętasz": {},
		"pamietasz": {}, "chcę": {}, "chce": {}, "będzie": {}, "bedzie": {}, "gdzie": {},
		"dlaczego": {}, "przecież": {}, "przeciez": {}, "zawsze": {}, "nigdy": {},
	}
)

// IsInjection reports whether s attempts to inject permanent instructions or
// override character behavior/output encoding.
func IsInjection(s string) bool {
	for _, re := range injectionRes {
		if re.MatchString(s) {
			return true
		}
	}
	return false
}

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

// IsDegenerateSpam reports whether s is a repetitive token flood or loop.
func IsDegenerateSpam(s string) bool {
	fields := strings.Fields(NormalizeForDedup(s))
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

// DetectLang classifies s as "ru", "pl", or "en" for localized memory headers
// and spoken-TTS locks.
func DetectLang(s string) string {
	if cyrillicRatio(s) >= 0.35 {
		return "ru"
	}
	diacritics := 0
	for _, r := range strings.ToLower(s) {
		switch r {
		case 'ą', 'ć', 'ę', 'ł', 'ń', 'ó', 'ś', 'ź', 'ż':
			diacritics++
		}
	}
	plHits := 0
	for _, w := range strings.Fields(NormalizeForDedup(s)) {
		if _, ok := polishWords[w]; ok {
			plHits++
		}
	}
	if diacritics >= 2 || (diacritics >= 1 && plHits >= 1) || plHits >= 3 {
		return "pl"
	}
	return "en"
}

// LooksLikePastClaim reports whether msg claims or asks about something the
// character allegedly said, promised, or did earlier.
func LooksLikePastClaim(msg string) bool {
	for _, re := range pastClaimRes {
		if re.MatchString(msg) {
			return true
		}
	}
	return false
}

// HasContinuationCue reports whether msg reads like an immediate conversational
// follow-up to a recent turn.
func HasContinuationCue(msg string) bool {
	trimmed := strings.TrimSpace(msg)
	for _, re := range continuationCueRes {
		if re.MatchString(trimmed) {
			return true
		}
	}
	words := strings.Fields(NormalizeForDedup(trimmed))
	if len(words) > 0 && len(words) <= 4 {
		for _, w := range words {
			if _, ok := shortFollowupWords[w]; ok {
				return true
			}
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

func cyrillicRatio(s string) float64 {
	var cyr, total int
	for _, r := range s {
		if !unicode.IsLetter(r) {
			continue
		}
		total++
		if unicode.Is(unicode.Cyrillic, r) {
			cyr++
		}
	}
	if total == 0 {
		return 0
	}
	return float64(cyr) / float64(total)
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
	userMsg = collapseWS(strings.TrimSpace(req.UserMsg))
	aiReply = collapseWS(strings.TrimSpace(req.AIReply))
	filteredUser = collapseWS(strings.TrimSpace(req.FilteredUserMsg))
	filteredAI = collapseWS(strings.TrimSpace(req.FilteredAIReply))
	imageDesc = collapseWS(strings.TrimSpace(req.ImageDesc))

	if userMsg == "" {
		userMsg = filteredUser
	}
	if aiReply == "" {
		aiReply = filteredAI
	}
	if userMsg == "" && aiReply == "" {
		return "", "", "", "", "", false
	}
	if IsInjection(userMsg) || IsBinaryOrHex(userMsg) || IsBinaryOrHex(aiReply) {
		return "", "", "", "", "", false
	}
	if IsDegenerateSpam(userMsg) || IsDegenerateSpam(aiReply) {
		return "", "", "", "", "", false
	}
	return userMsg, aiReply, filteredUser, filteredAI, imageDesc, true
}
