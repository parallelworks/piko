//go:build ignore

// Writes piko's emoji shortcodes to emoji_data.go for the terminal and to
// packages/code/src/emojiShortcodes.ts for the web, so both read one table.
package main

import (
	"bytes"
	"fmt"
	"go/format"
	"log"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/text/unicode/runenames"
	"golang.org/x/text/width"
)

const (
	zwj    = 0x200D
	vs16   = 0xFE0F
	keycap = 0x20E3
)

const webTable = "../../../../../packages/code/src/emojiShortcodes.ts"

// emojiRanges are the code points with Unicode's Emoji property, less the
// keycap bases, regional indicators, skin tones and hair styles, which are
// emoji only inside a sequence. 1FA70-1FAFF is emoji whole, so it is taken as a
// block and its unassigned code points are skipped.
var emojiRanges = [][2]rune{
	{0x00A9, 0x00A9}, {0x00AE, 0x00AE}, {0x203C, 0x203C}, {0x2049, 0x2049},
	{0x2122, 0x2122}, {0x2139, 0x2139}, {0x2194, 0x2199}, {0x21A9, 0x21AA},
	{0x231A, 0x231B}, {0x2328, 0x2328}, {0x23CF, 0x23CF}, {0x23E9, 0x23F3},
	{0x23F8, 0x23FA}, {0x24C2, 0x24C2}, {0x25AA, 0x25AB}, {0x25B6, 0x25B6},
	{0x25C0, 0x25C0}, {0x25FB, 0x25FE}, {0x2600, 0x2604}, {0x260E, 0x260E},
	{0x2611, 0x2611}, {0x2614, 0x2615}, {0x2618, 0x2618}, {0x261D, 0x261D},
	{0x2620, 0x2620}, {0x2622, 0x2623}, {0x2626, 0x2626}, {0x262A, 0x262A},
	{0x262E, 0x262F}, {0x2638, 0x263A}, {0x2640, 0x2640}, {0x2642, 0x2642},
	{0x2648, 0x2653}, {0x265F, 0x2660}, {0x2663, 0x2663}, {0x2665, 0x2666},
	{0x2668, 0x2668}, {0x267B, 0x267B}, {0x267E, 0x267F}, {0x2692, 0x2697},
	{0x2699, 0x2699}, {0x269B, 0x269C}, {0x26A0, 0x26A1}, {0x26A7, 0x26A7},
	{0x26AA, 0x26AB}, {0x26B0, 0x26B1}, {0x26BD, 0x26BE}, {0x26C4, 0x26C5},
	{0x26C8, 0x26C8}, {0x26CE, 0x26CF}, {0x26D1, 0x26D1}, {0x26D3, 0x26D4},
	{0x26E9, 0x26EA}, {0x26F0, 0x26F5}, {0x26F7, 0x26FA}, {0x26FD, 0x26FD},
	{0x2702, 0x2702}, {0x2705, 0x2705}, {0x2708, 0x270D}, {0x270F, 0x270F},
	{0x2712, 0x2712}, {0x2714, 0x2714}, {0x2716, 0x2716}, {0x271D, 0x271D},
	{0x2721, 0x2721}, {0x2728, 0x2728}, {0x2733, 0x2734}, {0x2744, 0x2744},
	{0x2747, 0x2747}, {0x274C, 0x274C}, {0x274E, 0x274E}, {0x2753, 0x2755},
	{0x2757, 0x2757}, {0x2763, 0x2764}, {0x2795, 0x2797}, {0x27A1, 0x27A1},
	{0x27B0, 0x27B0}, {0x27BF, 0x27BF}, {0x2934, 0x2935}, {0x2B05, 0x2B07},
	{0x2B1B, 0x2B1C}, {0x2B50, 0x2B50}, {0x2B55, 0x2B55}, {0x3030, 0x3030},
	{0x303D, 0x303D}, {0x3297, 0x3297}, {0x3299, 0x3299},
	{0x1F004, 0x1F004}, {0x1F0CF, 0x1F0CF}, {0x1F170, 0x1F171}, {0x1F17E, 0x1F17F},
	{0x1F18E, 0x1F18E}, {0x1F191, 0x1F19A}, {0x1F201, 0x1F202}, {0x1F21A, 0x1F21A},
	{0x1F22F, 0x1F22F}, {0x1F232, 0x1F23A}, {0x1F250, 0x1F251}, {0x1F300, 0x1F321},
	{0x1F324, 0x1F393}, {0x1F396, 0x1F397}, {0x1F399, 0x1F39B}, {0x1F39E, 0x1F3F0},
	{0x1F3F3, 0x1F3F5}, {0x1F3F7, 0x1F3FA}, {0x1F400, 0x1F4FD}, {0x1F4FF, 0x1F53D},
	{0x1F549, 0x1F54E}, {0x1F550, 0x1F567}, {0x1F56F, 0x1F570}, {0x1F573, 0x1F57A},
	{0x1F587, 0x1F587}, {0x1F58A, 0x1F58D}, {0x1F590, 0x1F590}, {0x1F595, 0x1F596},
	{0x1F5A4, 0x1F5A5}, {0x1F5A8, 0x1F5A8}, {0x1F5B1, 0x1F5B2}, {0x1F5BC, 0x1F5BC},
	{0x1F5C2, 0x1F5C4}, {0x1F5D1, 0x1F5D3}, {0x1F5DC, 0x1F5DE}, {0x1F5E1, 0x1F5E1},
	{0x1F5E3, 0x1F5E3}, {0x1F5E8, 0x1F5E8}, {0x1F5EF, 0x1F5EF}, {0x1F5F3, 0x1F5F3},
	{0x1F5FA, 0x1F64F}, {0x1F680, 0x1F6C5}, {0x1F6CB, 0x1F6D2}, {0x1F6D5, 0x1F6D8},
	{0x1F6DC, 0x1F6E5}, {0x1F6E9, 0x1F6E9}, {0x1F6EB, 0x1F6EC}, {0x1F6F0, 0x1F6F0},
	{0x1F6F3, 0x1F6FC}, {0x1F7E0, 0x1F7EB}, {0x1F7F0, 0x1F7F0}, {0x1F90C, 0x1F93A},
	{0x1F93C, 0x1F945}, {0x1F947, 0x1F9AF}, {0x1F9B4, 0x1F9FF}, {0x1FA70, 0x1FAFF},
}

// wideTextDefault are the emoji drawn wide that still default to text
// presentation. Every other wide emoji defaults to emoji presentation, and
// every narrow or ambiguous one to text.
var wideTextDefault = map[rune]bool{
	0x3030: true, 0x303D: true, 0x3297: true, 0x3299: true, 0x1F202: true, 0x1F237: true,
}

// roles pairs an object with the person it makes, who also comes as a man and
// a woman: "💻 technologist" names technologist, man_technologist and
// woman_technologist, and a person_ prefix is dropped for the man and the
// woman. Four fields name all three.
const roles = `
💻 technologist
🔬 scientist
🎨 artist
🚀 astronaut
🍳 cook
🌾 farmer
🚒 firefighter
🔧 mechanic
🏭 factory_worker
💼 office_worker
🎤 singer
🎓 student
🏫 teacher
⚖ judge
✈ pilot
⚕ health_worker
🦯 person_with_white_cane
🦼 person_in_motorized_wheelchair
🦽 person_in_manual_wheelchair
🍼 person_feeding_baby
🦰 red_haired_person red_haired_man red_haired_woman
🦱 curly_haired_person curly_haired_man curly_haired_woman
🦳 white_haired_person white_haired_man white_haired_woman
🦲 bald_person bald_man bald_woman
`

// gendered lists the people who also come as a man (♂) and a woman (♀),
// named man_<suffix> and woman_<suffix>, or by the two names given.
const gendered = `
🙍 frowning
🙎 pouting
🙅 gesturing_no
🙆 gesturing_ok
💁 tipping_hand
🙋 raising_hand
🧏 deaf_man deaf_woman
🙇 bowing
🤦 facepalming
🤷 shrugging
👮 police_officer
🕵 detective
💂 guard
👷 construction_worker
👳 wearing_turban
🤵 in_tuxedo
👰 with_veil
🦸 superhero
🦹 supervillain
🧙 mage
🧚 fairy
🧛 vampire
🧝 elf
🧞 genie
🧟 zombie
💆 getting_massage
💇 getting_haircut
🚶 walking
🧍 standing
🧎 kneeling
🏃 running
🧖 in_steamy_room
🧗 climbing
🏌 golfing
🏄 surfing
🚣 rowing_boat
🏊 swimming
⛹ bouncing_ball
🏋 lifting_weights
🚴 biking
🚵 mountain_biking
🤸 cartwheeling
🤼 men_wrestling women_wrestling
🤽 playing_water_polo
🤾 playing_handball
🤹 juggling
🧘 in_lotus_position
👱 blond_haired_man blond_haired_woman
🧔 bearded_man bearded_woman
`

const flags = `
AC AD AE AF AG AI AL AM AO AQ AR AS AT AU AW AX AZ
BA BB BD BE BF BG BH BI BJ BL BM BN BO BQ BR BS BT BV BW BY BZ
CA CC CD CF CG CH CI CK CL CM CN CO CP CQ CR CU CV CW CX CY CZ
DE DG DJ DK DM DO DZ
EA EC EE EG EH ER ES ET EU
FI FJ FK FM FO FR
GA GB GD GE GF GG GH GI GL GM GN GP GQ GR GS GT GU GW GY
HK HM HN HR HT HU
IC ID IE IL IM IN IO IQ IR IS IT
JE JM JO JP
KE KG KH KI KM KN KP KR KW KY KZ
LA LB LC LI LK LR LS LT LU LV LY
MA MC MD ME MF MG MH MK ML MM MN MO MP MQ MR MS MT MU MV MW MX MY MZ
NA NC NE NF NG NI NL NO NP NR NU NZ
OM
PA PE PF PG PH PK PL PM PN PR PS PT PW PY
QA
RE RO RS RU RW
SA SB SC SD SE SG SH SI SJ SK SL SM SN SO SR SS ST SV SX SY SZ
TA TC TD TF TG TH TJ TK TL TM TN TO TR TT TV TW TZ
UA UG UM UN US UY UZ
VA VC VE VG VI VN VU
WF WS
XK
YE YT
ZA ZM ZW
`

// Some flags also go by their bare code, as people have long typed them.
const bareFlags = "CN DE ES FR GB IT JP KR RU US"

var subdivisionFlags = [][2]string{{"england", "gbeng"}, {"scotland", "gbsct"}, {"wales", "gbwls"}}

var (
	validName = regexp.MustCompile(`^[a-z0-9_+-]+$`)
	hexSeq    = regexp.MustCompile(`^[0-9A-F]{4,6}(-[0-9A-F]{4,6})*$`)
	jsIdent   = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)
)

type table map[string]string

func (t table) add(name string, seq []rune) {
	if !validName.MatchString(name) {
		log.Fatalf("shortcode %q is not lowercase [a-z0-9_+-]", name)
	}
	if _, ok := t[name]; ok {
		log.Fatalf("shortcode %q is listed twice", name)
	}
	for _, r := range seq {
		if !inSequence(r) {
			log.Fatalf("shortcode %q: U+%04X is no part of an emoji", name, r)
		}
	}
	t[name] = qualify(seq)
}

func main() {
	log.SetFlags(0)
	t := table{}
	// emoji_names.txt holds one emoji per line, as itself or as its code points
	// in hex joined by "-", then its shortcodes.
	names, err := os.ReadFile("emoji_names.txt")
	if err != nil {
		log.Fatal(err)
	}
	for _, line := range lines(string(names)) {
		fields := strings.Fields(line)
		for _, name := range fields[1:] {
			t.add(name, parseGlyph(fields[0]))
		}
	}
	for _, line := range lines(roles) {
		fields := strings.Fields(line)
		object := parseGlyph(fields[0])
		names := fields[1:]
		if len(names) == 1 {
			suffix := strings.TrimPrefix(names[0], "person_")
			names = append(names, "man_"+suffix, "woman_"+suffix)
		}
		for i, person := range []rune{0x1F9D1, 0x1F468, 0x1F469} {
			t.add(names[i], append([]rune{person, zwj}, object...))
		}
	}
	for _, line := range lines(gendered) {
		fields := strings.Fields(line)
		base := parseGlyph(fields[0])
		names := fields[1:]
		if len(names) == 1 {
			names = []string{"man_" + names[0], "woman_" + names[0]}
		}
		t.add(names[0], append(slices.Clone(base), zwj, 0x2642))
		t.add(names[1], append(slices.Clone(base), zwj, 0x2640))
	}
	for i, name := range []string{"hash", "asterisk", "zero", "one", "two", "three", "four", "five", "six", "seven", "eight", "nine"} {
		t.add(name, []rune{rune("#*0123456789"[i]), keycap})
	}
	t.add("keycap_ten", []rune{0x1F51F})
	for h := range rune(12) {
		t.add(fmt.Sprintf("clock%d", h+1), []rune{0x1F550 + h})
		t.add(fmt.Sprintf("clock%d30", h+1), []rune{0x1F55C + h})
	}
	for _, code := range strings.Fields(flags) {
		t.add("flag_"+strings.ToLower(code), regionFlag(code))
	}
	for _, code := range strings.Fields(bareFlags) {
		t.add(strings.ToLower(code), regionFlag(code))
	}
	t.add("uk", regionFlag("GB"))
	for _, f := range subdivisionFlags {
		t.add(f[0], subdivisionFlag(f[1]))
	}
	handWritten := len(t)

	named := map[string]bool{}
	for _, glyph := range t {
		named[glyph] = true
	}
	for _, rg := range emojiRanges {
		for r := rg[0]; r <= rg[1]; r++ {
			unicodeName := runenames.Name(r)
			if unicodeName == "" || named[qualify([]rune{r})] {
				continue
			}
			name := strings.ToLower(strings.NewReplacer(" ", "_", "-", "_").Replace(unicodeName))
			if glyph, taken := t[name]; taken {
				log.Printf("U+%04X %s goes unnamed: %s is %s", r, unicodeName, name, glyph)
				continue
			}
			t.add(name, []rune{r})
		}
	}

	sorted := make([]string, 0, len(t))
	for name := range t {
		sorted = append(sorted, name)
	}
	slices.Sort(sorted)
	writeGo(t, sorted)
	writeTS(t, sorted)
	log.Printf("%d shortcodes: %d hand-written, %d from Unicode names", len(t), handWritten, len(t)-handWritten)
}

func lines(s string) []string {
	return slices.DeleteFunc(strings.Split(s, "\n"), func(line string) bool { return strings.TrimSpace(line) == "" })
}

func parseGlyph(s string) []rune {
	if !hexSeq.MatchString(s) {
		return []rune(s)
	}
	var seq []rune
	for _, h := range strings.Split(s, "-") {
		n, err := strconv.ParseUint(h, 16, 32)
		if err != nil {
			log.Fatal(err)
		}
		seq = append(seq, rune(n))
	}
	return seq
}

func regionFlag(code string) []rune {
	return []rune{0x1F1E6 + rune(code[0]-'A'), 0x1F1E6 + rune(code[1]-'A')}
}

func subdivisionFlag(tag string) []rune {
	seq := []rune{0x1F3F4}
	for _, c := range tag {
		seq = append(seq, 0xE0000+c)
	}
	return append(seq, 0xE007F)
}

// qualify writes seq as it is meant to be shown: U+FE0F after each emoji that
// defaults to text presentation, and between a keycap's base and its keycap.
func qualify(seq []rune) string {
	seq = slices.DeleteFunc(slices.Clone(seq), func(r rune) bool { return r == vs16 })
	var b strings.Builder
	for i, r := range seq {
		b.WriteRune(r)
		if textDefault(r) || (i+1 < len(seq) && seq[i+1] == keycap) {
			b.WriteRune(vs16)
		}
	}
	return b.String()
}

func textDefault(r rune) bool {
	return isEmoji(r) && (width.LookupRune(r).Kind() != width.EastAsianWide || wideTextDefault[r])
}

func isEmoji(r rune) bool {
	for _, rg := range emojiRanges {
		if r >= rg[0] && r <= rg[1] {
			return true
		}
	}
	return false
}

func inSequence(r rune) bool {
	switch {
	case isEmoji(r), r == zwj, r == vs16, r == keycap, strings.ContainsRune("#*0123456789", r):
		return true
	case r >= 0x1F1E6 && r <= 0x1F1FF, r >= 0x1F9B0 && r <= 0x1F9B3, r >= 0xE0020 && r <= 0xE007F:
		return true
	}
	return false
}

func writeGo(t table, names []string) {
	var b bytes.Buffer
	b.WriteString("// Code generated by emoji_data_gen.go; DO NOT EDIT.\n\npackage tui\n\n")
	b.WriteString("// emojiShortcodes holds one \"<shortcode> <glyph>\" per line, sorted by shortcode.\n")
	b.WriteString("const emojiShortcodes = `")
	for i, name := range names {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(name + " " + t[name])
	}
	b.WriteString("`\n")
	src, err := format.Source(b.Bytes())
	if err != nil {
		log.Fatal(err)
	}
	write("emoji_data.go", src)
}

func writeTS(t table, names []string) {
	var b bytes.Buffer
	b.WriteString("// Code generated by cmd/cli/cmd/code/tui/emoji_data_gen.go; DO NOT EDIT.\n\n")
	b.WriteString("/** Emoji by shortcode, without colons. */\n")
	b.WriteString("export const nameToEmoji: Readonly<Record<string, string>> = Object.freeze({\n")
	for _, name := range names {
		key := name
		if !jsIdent.MatchString(name) {
			key = "'" + name + "'"
		}
		fmt.Fprintf(&b, "  %s: '%s',\n", key, t[name])
	}
	b.WriteString("})\n")
	write(webTable, b.Bytes())
}

func write(path string, data []byte) {
	if err := os.WriteFile(path, data, 0o644); err != nil {
		log.Fatal(err)
	}
}
