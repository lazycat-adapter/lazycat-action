package official

import (
	"encoding/json"
	"regexp"
	"strings"
	"unicode"
)

type changelogLanguageError struct{}

func (changelogLanguageError) Error() string {
	return "unable to determine changelog language; provide Chinese or English prose, or set a single changelog_locales hint to [zh] or [en]"
}

func (err changelogLanguageError) PublicErrorDetail() string { return err.Error() }

var (
	changelogHTMLCode = regexp.MustCompile(`(?is)<pre\b[^>]*>.*?</pre\s*>|<code\b[^>]*>.*?</code\s*>|<!--.*?-->`)
	changelogLangMark = regexp.MustCompile(`(?i)<!--\s*lang\s*:\s*([a-z]{2}(?:-[a-z0-9]+)?)\s*-->`)
	changelogHTMLTag  = regexp.MustCompile(`<[^>\n]+>`)
	changelogImage    = regexp.MustCompile(`!\[[^\]\n]*\]\([^\n)]*\)`)
	changelogLink     = regexp.MustCompile(`\[([^\]\n]*)\]\([^\n)]*\)`)
	changelogURL      = regexp.MustCompile(`(?i)(?:https?://|www\.)[^\s<>()，。；、！？」”]+`)
	changelogCode     = regexp.MustCompile("`+[^`\n]*`+")
	changelogHeader   = regexp.MustCompile(`^Upstream v?[0-9][A-Za-z0-9.+-]*(?: \(since [A-Za-z0-9.+-]+\))?$`)
	changelogCommit   = regexp.MustCompile(`(?i)^(?:feat|fix|chore|docs|refactor|perf|test|build|ci|style|revert)(?:\([^)]*\))?!?:\s*`)
	changelogWord     = regexp.MustCompile(`[A-Za-z][A-Za-z0-9._/@:+-]*`)
)

// localizedChangelog supports explicit bilingual JSON maps or <!-- lang:xx -->
// markdown sections, and otherwise labels the original once so the store fills
// missing languages. Legacy locale lists are hints for ambiguous text, never
// translation targets.
func localizedChangelog(text string, locales []string) (map[string]string, error) {
	if explicit, ok := parseExplicitBilingualChangelog(text); ok {
		return explicit, nil
	}
	language := detectChangelogLanguage(text)
	if language == "" {
		language = changelogLanguageHint(locales)
	}
	if language == "" {
		return nil, changelogLanguageError{}
	}
	return map[string]string{language: text}, nil
}

func parseExplicitBilingualChangelog(text string) (map[string]string, bool) {
	trimmed := strings.TrimSpace(text)
	if strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}") {
		var parsed map[string]string
		if json.Unmarshal([]byte(trimmed), &parsed) == nil && len(parsed) > 0 {
			result := make(map[string]string, len(parsed))
			for key, value := range parsed {
				locale := strings.ToLower(strings.TrimSpace(key))
				content := strings.TrimSpace(value)
				if !supportedExplicitLocale(locale) || content == "" {
					return nil, false
				}
				result[locale] = content
			}
			return result, true
		}
	}
	matches := changelogLangMark.FindAllStringSubmatchIndex(text, -1)
	if len(matches) == 0 {
		return nil, false
	}
	result := make(map[string]string, len(matches))
	for i, match := range matches {
		locale := strings.ToLower(strings.TrimSpace(text[match[2]:match[3]]))
		if !supportedExplicitLocale(locale) {
			return nil, false
		}
		start := match[1]
		end := len(text)
		if i+1 < len(matches) {
			end = matches[i+1][0]
		}
		content := strings.TrimSpace(text[start:end])
		if content == "" {
			return nil, false
		}
		result[locale] = content
	}
	if len(result) == 0 {
		return nil, false
	}
	return result, true
}

func supportedExplicitLocale(locale string) bool {
	switch locale {
	case "zh", "en", "zh-cn", "zh-tw", "en-us":
		return true
	default:
		return false
	}
}

// This is a lightweight zh/en heuristic, not a general language classifier.
// A 2:1 Han-to-prose-word threshold allows English names in Chinese notes.
// Technical identifiers and markup are excluded from that comparison.
func detectChangelogLanguage(text string) string {
	text = changelogHTMLCode.ReplaceAllString(text, " ")
	var prose strings.Builder
	var fence byte
	var fenceLength int
	for index, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if index == 0 && changelogHeader.MatchString(line) {
			continue
		}
		if fence != 0 {
			if strings.HasPrefix(line, strings.Repeat(string(fence), fenceLength)) && strings.Trim(line, string(fence)+" \t") == "" {
				fence = 0
			}
			continue
		}
		if strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
			fence = line[0]
			fenceLength = len(line) - len(strings.TrimLeft(line, string(fence)))
			continue
		}
		line = changelogCommit.ReplaceAllString(strings.TrimLeft(line, "-*+># \t"), "")
		prose.WriteString(line)
		prose.WriteByte('\n')
	}
	text = changelogImage.ReplaceAllString(prose.String(), " ")
	text = changelogLink.ReplaceAllString(text, "$1")
	text = changelogURL.ReplaceAllString(text, " ")
	text = changelogHTMLTag.ReplaceAllString(text, " ")
	text = changelogCode.ReplaceAllString(text, " ")
	chinese, latinLetters, otherLetters, englishWords, latinWords := 0, 0, 0, 0, 0
	for _, char := range text {
		if unicode.Is(unicode.Han, char) {
			chinese++
		} else if unicode.Is(unicode.Latin, char) {
			latinLetters++
		} else if unicode.IsLetter(char) {
			otherLetters++
		}
	}
	zhEnLetters := chinese + latinLetters
	if otherLetters > 0 && (zhEnLetters == 0 || otherLetters*4 >= zhEnLetters) {
		// Reject predominantly non-Chinese/English scripts (e.g., Japanese, Korean, Russian)
		// while tolerating incidental foreign language names like "Русский" in zh/en notes.
		return ""
	}
	for _, word := range changelogWord.FindAllString(text, -1) {
		word = strings.Trim(word, ".:+-")
		upper, identifier := 0, false
		for _, char := range word {
			if unicode.IsUpper(char) {
				upper++
			}
			if !unicode.IsLetter(char) && char != '-' {
				identifier = true
			}
		}
		if !identifier && len(word) > 1 {
			latinWords++
			if upper <= 1 || upper == len(word) && len(word) > 4 {
				englishWords++
			}
		}
	}
	if chinese > 0 && chinese >= 2*englishWords {
		return "zh"
	}
	if latinWords > 0 {
		return "en"
	}
	return ""
}

func changelogLanguageHint(locales []string) string {
	hint := ""
	for _, locale := range locales {
		locale = strings.ToLower(strings.TrimSpace(locale))
		if locale == "" {
			continue
		}
		if locale != "zh" && locale != "en" || hint != "" && hint != locale {
			return ""
		}
		hint = locale
	}
	return hint
}
