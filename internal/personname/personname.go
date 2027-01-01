// Package personname picks the name a message greets a person by. Contact lists hold what a till or
// an import typed ("MR JOHN MBALE", "Linda Soap", "Customer 00", "Registry owner"), so the field is
// not always a name; a message to such a contact opens "Dear esteemed client" (owner, 1 January 2027).
//
// The checks stay few on purpose. People have one-letter names and names with accents, apostrophes
// and hyphens (W3C, Personal names around the world), so only a known stand-in word or text that
// cannot be a name is turned down.
package personname

import (
	"html"
	"strings"
	"unicode"
)

// Esteemed stands in for a name we do not have: "Dear esteemed client".
const Esteemed = "esteemed client"

// titles go before the name they belong to ("Mr John"); alone they name nobody.
var titles = map[string]string{
	"mr": "Mr", "mister": "Mr", "mrs": "Mrs", "ms": "Ms", "miss": "Miss", "madam": "Madam", "sir": "Sir",
	"dr": "Dr", "doctor": "Dr", "prof": "Prof", "professor": "Prof", "eng": "Eng", "engineer": "Eng",
	"rev": "Rev", "reverend": "Rev", "pastor": "Pastor", "bishop": "Bishop", "hon": "Hon",
	"mama": "Mama", "baba": "Baba", "mwalimu": "Mwalimu",
}

// standIns are words typed where the name was not known. Add a word only when nobody is called it.
var standIns = set(`account admin administrator anonymous buyer cash client clients contact customer customers
	custtomer default demo dummy guest lead member n/a na name nil nobody none null owner person placeholder recipient
	registry sample staff supplier test tester testing undefined unknown unnamed user visitor walk walk-in walkin`)

// firms open the name of a business or a place, so they are no first name ("Hotel Paradise").
var firms = set(`bank company hotel kwa ministry new no office school shop the`)

func set(words string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(words) {
		m[w] = true
	}
	return m
}

// Of is the name to greet with: the first name in the field, with its title when it has one
// ("MR JOHN MBALE" is "Mr John", "Linda Soap" is "Linda"). full is the whole name when there is
// one, for a field that holds the title alone. It is "" when no name can be made out.
func Of(first, full string) string {
	words := strings.Fields(html.UnescapeString(first))
	if len(words) == 1 && titles[key(words[0])] != "" {
		if all := strings.Fields(html.UnescapeString(full)); len(all) > 1 {
			words = all
		}
	}
	title := ""
	if len(words) > 1 {
		if title = titles[key(words[0])]; title != "" {
			words = words[1:]
		}
	}
	if len(words) == 0 {
		return ""
	}
	n := letters(words[0])
	if low := strings.ToLower(n); !written(n) || standIns[low] || firms[low] || titles[key(n)] != "" {
		return ""
	}
	if n = tidy(n); title != "" {
		return title + " " + n
	}
	return n
}

// Full is the whole name as given, else Esteemed when it is empty or opens with a stand-in. It is
// for messages that greet by the name on an order, an invoice or a booking, which may be a business
// ("Hotel Paradise", "A&B Ltd"), so only a stand-in, a lone title or broken text is turned down.
func Full(name string) string {
	words := strings.Fields(html.UnescapeString(name))
	if len(words) == 0 {
		return Esteemed
	}
	name = strings.Join(words, " ")
	first := strings.ToLower(letters(words[0]))
	if standIns[first] || letters(name) == "" || strings.ContainsAny(name, "<>{}") || (len(words) == 1 && titles[key(words[0])] != "") {
		return Esteemed
	}
	return name
}

func key(w string) string { return strings.ToLower(strings.Trim(w, ".,")) }

// letters drops what is not a letter from both ends ("<test", "Emily3", "Hellen.").
func letters(w string) string {
	return strings.TrimFunc(w, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsMark(r) })
}

// written says n can be a written name: letters of any script, with apostrophes, hyphens and dots.
func written(n string) bool {
	for _, r := range n {
		if !unicode.IsLetter(r) && !unicode.IsMark(r) && !strings.ContainsRune("'’ʼ`-.", r) {
			return false
		}
	}
	return n != ""
}

// tidy writes a name typed all in capitals or all in small letters the usual way. Initials and
// short forms with no vowel (TJ, JNB) stay as they are.
func tidy(n string) string {
	r := []rune(n)
	if strings.ToUpper(n) == n && len(r) > 2 && strings.ContainsAny(strings.ToLower(n), "aeiouy") {
		r = []rune(strings.ToLower(n))
		for i := 1; i < len(r); i++ {
			if r[i-1] == '-' {
				r[i] = unicode.ToUpper(r[i])
			}
		}
	}
	r[0] = unicode.ToUpper(r[0])
	return string(r)
}
