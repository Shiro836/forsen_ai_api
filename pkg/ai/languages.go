package ai

import "strings"

// Language describes one IndexTTS language tag and its preview sample text.
type Language struct {
	Code       string
	Name       string
	SampleText string
}

// Languages lists every language accepted by the IndexTTS API, sorted by name.
var Languages = []Language{
	{Code: "ar", Name: "Arabic", SampleText: "يا إلهي، شكراً جزيلاً لك"},
	{Code: "ba", Name: "Bashkir", SampleText: "эй хоҙайым, бик ҙур рәхмәт"},
	{Code: "be", Name: "Belarusian", SampleText: "о божа, вялікі дзякуй"},
	{Code: "bg", Name: "Bulgarian", SampleText: "о боже, благодаря ти много"},
	{Code: "ca", Name: "Catalan", SampleText: "oh déu meu, moltes gràcies"},
	{Code: "cs", Name: "Czech", SampleText: "panebože, moc děkuji"},
	{Code: "da", Name: "Danish", SampleText: "åh gud, tusind tak"},
	{Code: "de", Name: "German", SampleText: "oh mein Gott, vielen Dank"},
	{Code: "el", Name: "Greek", SampleText: "θεέ μου, ευχαριστώ πολύ"},
	{Code: "en", Name: "English", SampleText: "oh my god, thank you so much"},
	{Code: "es", Name: "Spanish", SampleText: "dios mío, muchas gracias"},
	{Code: "et", Name: "Estonian", SampleText: "issand jumal, suur aitäh"},
	{Code: "fa", Name: "Persian", SampleText: "وای خدای من، خیلی ممنونم"},
	{Code: "fi", Name: "Finnish", SampleText: "voi luoja, kiitos paljon"},
	{Code: "fr", Name: "French", SampleText: "oh mon dieu, merci beaucoup"},
	{Code: "hi", Name: "Hindi", SampleText: "हे भगवान, बहुत बहुत धन्यवाद"},
	{Code: "hr", Name: "Croatian", SampleText: "o moj bože, hvala ti puno"},
	{Code: "hu", Name: "Hungarian", SampleText: "úristen, nagyon köszönöm"},
	{Code: "id", Name: "Indonesian", SampleText: "ya ampun, terima kasih banyak"},
	{Code: "it", Name: "Italian", SampleText: "oh mio dio, grazie mille"},
	{Code: "ja", Name: "Japanese", SampleText: "うわあ、本当にありがとう"},
	{Code: "kk", Name: "Kazakh", SampleText: "ойпырмай, көп рақмет"},
	{Code: "ko", Name: "Korean", SampleText: "세상에, 정말 감사합니다"},
	{Code: "lt", Name: "Lithuanian", SampleText: "o dieve, labai ačiū"},
	{Code: "lv", Name: "Latvian", SampleText: "ak dievs, liels paldies"},
	{Code: "nl", Name: "Dutch", SampleText: "oh mijn god, heel erg bedankt"},
	{Code: "no", Name: "Norwegian", SampleText: "herregud, tusen takk"},
	{Code: "pl", Name: "Polish", SampleText: "o mój boże, bardzo dziękuję"},
	{Code: "pt", Name: "Portuguese", SampleText: "meu deus, muito obrigado"},
	{Code: "ro", Name: "Romanian", SampleText: "doamne, mulțumesc mult"},
	{Code: "ru", Name: "Russian", SampleText: "о боже, спасибо большое"},
	{Code: "sk", Name: "Slovak", SampleText: "panebože, veľmi pekne ďakujem"},
	{Code: "sl", Name: "Slovenian", SampleText: "o moj bog, najlepša hvala"},
	{Code: "sr", Name: "Serbian", SampleText: "o moj bože, hvala ti mnogo"},
	{Code: "sv", Name: "Swedish", SampleText: "herregud, tack så mycket"},
	{Code: "th", Name: "Thai", SampleText: "โอ้พระเจ้า ขอบคุณมากเลย"},
	{Code: "tr", Name: "Turkish", SampleText: "aman tanrım, çok teşekkür ederim"},
	{Code: "tt", Name: "Tatar", SampleText: "и ходаем, бик зур рәхмәт"},
	{Code: "uk", Name: "Ukrainian", SampleText: "о боже, дуже дякую"},
	{Code: "vi", Name: "Vietnamese", SampleText: "trời ơi, cảm ơn bạn nhiều lắm"},
	{Code: "zh", Name: "Chinese", SampleText: "天哪，太感谢你了"},
}

var languagesByCode = func() map[string]Language {
	m := make(map[string]Language, len(Languages))
	for _, l := range Languages {
		m[l.Code] = l
	}
	return m
}()

// IsLanguage reports whether code is a supported language tag (case-insensitive).
func IsLanguage(code string) bool {
	_, ok := languagesByCode[strings.ToLower(code)]
	return ok
}

// LanguageByCode looks up a supported language by two-letter code (case-insensitive).
func LanguageByCode(code string) (Language, bool) {
	l, ok := languagesByCode[strings.ToLower(code)]
	return l, ok
}

const (
	langMarkerStart = "\x01lang:"
	langMarkerEnd   = "\x01"
)

// InsertLanguage encodes a forced language code into the text as an inline
// marker so it travels through the engine-agnostic TTS path unchanged.
// Unknown codes are dropped.
func InsertLanguage(text, lang string) string {
	l, ok := LanguageByCode(lang)
	if !ok {
		return text
	}

	return langMarkerStart + l.Code + langMarkerEnd + text
}

// ExtractLanguage strips the marker produced by InsertLanguage and returns the
// remaining text together with the canonical language code.
func ExtractLanguage(text string) (string, string) {
	clean, raw, ok := extractControlMarker(text, langMarkerStart)
	if !ok {
		return text, ""
	}

	l, valid := LanguageByCode(raw)
	if !valid {
		return clean, ""
	}

	return clean, l.Code
}

func extractControlMarker(text, targetStart string) (string, string, bool) {
	var kept strings.Builder
	rest := text
	found := false
	val := ""

	for {
		var prefix string
		switch {
		case strings.HasPrefix(rest, emotionMarkerStart):
			prefix = emotionMarkerStart
		case strings.HasPrefix(rest, langMarkerStart):
			prefix = langMarkerStart
		default:
			if !found {
				return text, "", false
			}
			kept.WriteString(rest)
			return kept.String(), val, true
		}

		after := rest[len(prefix):]
		body, tail, ok := strings.Cut(after, "\x01")
		if !ok {
			if !found {
				return text, "", false
			}
			kept.WriteString(rest)
			return kept.String(), val, true
		}

		if prefix == targetStart && !found {
			val = body
			found = true
		} else {
			kept.WriteString(prefix)
			kept.WriteString(body)
			kept.WriteByte('\x01')
		}
		rest = tail
	}
}
