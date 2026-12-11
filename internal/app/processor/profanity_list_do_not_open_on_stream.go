package processor

var GlobalSwears = []string{
	// Race
	`n+i+g+(a+|e+r+)s*`,
	`nickers?`,
	`n[i1]g+`,
	`negros?`,
	`knee ?grows?`,
	`knee ?gears?`,
	`\bcoon\b`,
	`jig+ers?`,
	`wig+ers?`,
	`n[iey1]+(?:\s*|[-_])*?(?:g+|j+)[aeiouy]*(?:r+|y+)?s*`,
	// --
	`chinks?`,
	`zipperheads?`,
	`gooks?`,
	// --
	`wetbacks?`,
	// --
	`kikes?`,
	`heeb`,
	`hebe`,
	`hymie`,
	`goys?`,
	// --
	`gusanos?`,

	// Identity
	`(\bfag+s?\b|fag+ots?)`,
	`fag+s?`,
	`tran+(y|ie)s?`,
	`troons?`,
	`shemales?`,

	// Ableist
	// `tard`,
	// `sperg`,

	`\bkys\b`,
	`kill ?(your|him|her|the[my])sel(f|ves)`,

	`\bg?rap(e|ist|ing|ed)\b`,

	// multi-char CJK / Japanese / Arabic unambiguous slur spellings
	`尼哥`,
	`黑鬼`,
	`ニガー`,
	`نيجا`,
	`نيجر`,
	`نيغر`,
	`نيغا`,
	`فاجوت`,
}

// GlobalSwearsWhitelist holds lowercase exact tokens (the full enclosing word
// or cross-word phrase around a match) exempt from GlobalSwears only; per-user
// filter rules still match them.
var GlobalSwearsWhitelist = map[string]struct{}{
	// night / knight
	"night": {}, "nights": {}, "nightly": {}, "nighttime": {},
	"nightmare": {}, "nightmares": {}, "nightfall": {}, "nightlight": {},
	"nightstand": {}, "nightclub": {}, "nightclubs": {}, "nightlife": {},
	"nightshade": {}, "nightshift": {}, "nightwatch": {}, "nightcap": {},
	"nightgown": {}, "nightingale": {}, "nightbot": {}, "nightfowl": {},
	"nightwarden": {}, "nightbreaker": {},
	"tonight": {}, "midnight": {}, "goodnight": {}, "overnight": {},
	"fortnight": {}, "fortnights": {}, "weeknight": {}, "weeknights": {},
	"knight": {}, "knights": {}, "knightly": {}, "knighthood": {}, "arknights": {},

	// neg*
	"negative": {}, "negatively": {}, "negatives": {}, "negativity": {},
	"neglect": {}, "neglected": {}, "neglecting": {}, "neglects": {}, "neglectful": {},
	"negligence": {}, "negligent": {}, "negligible": {},
	"negotiate": {}, "negotiated": {}, "negotiates": {}, "negotiating": {},
	"negotiation": {}, "negotiations": {}, "negotiator": {}, "negotiators": {}, "negotiable": {},
	"negate": {}, "negated": {}, "negates": {}, "negating": {}, "negation": {},
	"renegade": {}, "renegades": {},
	"negev": {}, "vinegar": {}, "vinegary": {}, "schwarzenegger": {},

	// neigh*
	"neighbor": {}, "neighbors": {}, "neighboring": {}, "neighborhood": {}, "neighborhoods": {},
	"neighbour": {}, "neighbours": {}, "neighbouring": {}, "neighbourhood": {}, "neighbourhoods": {},

	// other safe words / proper nouns
	"enigma": {}, "enigmas": {}, "enigmatic": {}, "benign": {},
	"minigun": {}, "miniguns": {}, "snickers": {}, "shenanigans": {},
	"shinigami": {}, "pochinki": {},
	"nigeria": {}, "nigerian": {}, "nigerians": {}, "montenegro": {}, "senegal": {},
	"dojigger": {}, "doojigger": {}, "rejigger": {},
	"könig": {}, "königsberg": {},

	// Polish / Czech
	"zamknij": {}, "śniegu": {}, "niego": {}, "nigdy": {}, "jednej": {},
	"własnej": {}, "później": {}, "najfajniejsza": {}, "wyłącznego": {},
	"przynajmniej": {}, "istnieje": {}, "innego": {}, "wolnego": {},
	"czarnego": {}, "konkretnego": {}, "ostatecznego": {}, "ulubionego": {},
	"kontrolowanego": {}, "rodzinnej": {}, "seksualnej": {}, "powszechnej": {},
	"absolutnej": {}, "prywatnej": {}, "słonecznej": {}, "tropikalnej": {},
	"kryminalnej": {}, "najważniejsze": {}, "najpotężniejszym": {},
	"mniejszy": {}, "mniejszym": {}, "zmniejsza": {}, "wyjaśnij": {},
	"upadnij": {}, "zacznijmy": {}, "pociągnij": {}, "nijaki": {},
	"nejsou": {}, "nejlepší": {}, "nejspíš": {}, "nejde": {},

	// common cross-word phrases
	"one game": {}, "one guy": {}, "one go": {}, "one girl": {}, "one joke": {},
	"one good": {}, "one god": {}, "one just": {}, "one get": {}, "one gaming": {},
	"one getting": {}, "one giant": {}, "one galaxy": {}, "one gives": {}, "one gra": {},
	"machine gun": {}, "machine guns": {},
	"many genders": {}, "many great": {}, "many gods": {}, "many games": {},
	"many game": {}, "many good": {}, "many guns": {}, "many grams": {},
	"many greetings": {}, "many give": {}, "many juicers": {}, "many gpus": {}, "many glasses": {},
	"any good": {}, "any given": {}, "any genuine": {}, "any game": {},
	"any games": {}, "any gold": {}, "any guy": {}, "any joy": {},
	"any group": {}, "any gameplay": {}, "any guides": {}, "any gods": {},
	"any judge": {}, "any gta": {},
	"everyone just": {}, "everyone gets": {}, "everyone goes": {}, "everyone gave": {},
	"everyone give": {}, "everyone get": {}, "everyone gear": {},
	"someone gets": {}, "someone gives": {}, "someone genuinely": {},
	"online game": {}, "online games": {}, "online gaming": {}, "online guides": {},
	"funny joke": {}, "funny jokes": {}, "funny guy": {}, "unfunny joke": {}, "unfunny gif": {},
	"money grab": {}, "money grabbers": {}, "money goes": {}, "money give": {}, "money guy": {},
	"mini-games": {}, "fine game": {}, "lane gank": {}, "define gender": {},
	"nie jedz": {}, "nie jest": {}, "nie jestem": {}, "nie grasz": {},
	"mnie jaja": {}, "pewnie jakiś": {},
}

// cmonBruh
