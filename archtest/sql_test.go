package archtest

import (
	"strings"
	"testing"
)

func TestDefaultKeyName(t *testing.T) {
	for _, tc := range []struct {
		table   string
		columns []string
		want    string
	}{
		{"orders", []string{"user_id"}, "orders_user_id_fkey"},
		{"orders", []string{"a", "b"}, "orders_a_b_fkey"},
		// PostgreSQL shortens the longer part until the name fits 63 bytes.
		{strings.Repeat("t", 60), []string{"user_id"}, strings.Repeat("t", 50) + "_user_id_fkey"},
	} {
		got := defaultKeyName(tc.table, tc.columns)
		if got != tc.want || len(got) > 63 {
			t.Errorf("defaultKeyName(%q, %v) = %q, want %q", tc.table, tc.columns, got, tc.want)
		}
	}
}

func TestLexSQL(t *testing.T) {
	toks, comments := lexSQL("SELECT E'it\\'s', 'a''b', \"Odd \"\"name\", $1, $tag$ body; $tag$ -- note\n/* outer /* inner */ still */ x;", 1)
	var kinds []tokenKind
	for _, tok := range toks {
		kinds = append(kinds, tok.kind)
	}
	want := []tokenKind{tokIdent, tokString, tokPunct, tokString, tokPunct, tokQuoted, tokPunct, tokParam, tokPunct, tokDollar, tokIdent, tokPunct}
	if len(kinds) != len(want) {
		t.Fatalf("tokens %+v", toks)
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Fatalf("token %d: %+v", i, toks[i])
		}
	}
	if toks[5].text != `Odd "name` || toks[9].text != " body; " || toks[10].line != 2 {
		t.Errorf("tokens %+v", toks)
	}
	if len(comments) != 2 || strings.TrimSpace(comments[0].text) != "note" || !strings.Contains(comments[1].text, "still") {
		t.Errorf("comments %+v", comments)
	}
}
