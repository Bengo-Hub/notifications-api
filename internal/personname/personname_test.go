package personname

import "testing"

func TestOf(t *testing.T) {
	for _, c := range []struct{ first, full, want string }{
		// What people are really called, kept as it is.
		{"Jedidah", "", "Jedidah"}, {"O", "", "O"}, {"TJ", "", "TJ"}, {"Zoë", "", "Zoë"}, {"Ng'ethe", "", "Ng'ethe"},
		{"Anne-Marie", "", "Anne-Marie"}, {"明", "", "明"}, {"Joy", "", "Joy"}, {"Gift", "", "Gift"}, {"Hadia", "", "Hadia"},
		// A name with more typed after it, or in capitals.
		{"Linda Soap", "", "Linda"}, {"Doris 1", "", "Doris"}, {"Emily3", "", "Emily"}, {"Ann Customer", "", "Ann"},
		{"Hellen.", "", "Hellen"}, {"Grace🌸", "", "Grace"}, {"DAVID", "", "David"}, {"wanjala", "", "Wanjala"},
		{"ANNE-MARIE", "", "Anne-Marie"}, {"KCR", "", "KCR"},
		// Titles.
		{"MR JOHN MBALE", "", "Mr John"}, {"Dr. David . K", "", "Dr David"}, {"Mama Njeri", "", "Mama Njeri"},
		{"MR SOLOMON NG&#039;ETHE", "", "Mr Solomon"}, {"MR", "MR ANDREW MBALE", "Mr Andrew"}, {"MR", "MR", ""}, {"Mrs", "", ""},
		// No name at all.
		{"", "", ""}, {"  ", "", ""}, {"Registry", "Registry owner", ""}, {"Customer 00", "", ""}, {"Client Baby Bag", "", ""},
		{"Walk-in", "Walk-in Customer", ""}, {"<test", "", ""}, {"WTF,LESLY?!🥀", "", ""}, {"Neha_play Dough", "", ""},
		{"Hotel", "Hotel Paradise", ""}, {"MINISTRY", "", ""}, {"Kwa Mwangi", "", ""}, {"MR 103 BUSIA", "", ""}, {"0712345678", "", ""}, {"jane@gmail.com", "", ""}, {"{first_name}", "", ""}, {"🌸", "", ""},
	} {
		if got := Of(c.first, c.full); got != c.want {
			t.Errorf("Of(%q, %q) = %q, want %q", c.first, c.full, got, c.want)
		}
	}
}

func TestFull(t *testing.T) {
	for in, want := range map[string]string{
		"Jedidah Ragen": "Jedidah Ragen", " Amina  Hassan ": "Amina Hassan", "MR JOHN MBALE": "MR JOHN MBALE",
		"Registry owner": Esteemed, "Walk-in Customer": Esteemed, "": Esteemed, "<nil>": Esteemed, "MR": Esteemed, "007": Esteemed,
		"Hotel Paradise": "Hotel Paradise", "A&B Ltd": "A&B Ltd", "3M Kenya": "3M Kenya", "The Nook Busia": "The Nook Busia",
	} {
		if got := Full(in); got != want {
			t.Errorf("Full(%q) = %q, want %q", in, got, want)
		}
	}
}
