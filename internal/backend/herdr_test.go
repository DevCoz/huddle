package backend

import "testing"

func TestHerdrAddressAndSocketParsing(t *testing.T) {
	q := FormatHerdrAddr("huddle2-e2e", "w1:t2:p3")
	if q != "herdr:huddle2-e2e:w1:t2:p3" {
		t.Fatalf("FormatHerdrAddr = %q", q)
	}
	sess, pane, ok := ParseHerdrAddr(q)
	if !ok || sess != "huddle2-e2e" || pane != "w1:t2:p3" {
		t.Fatalf("ParseHerdrAddr(%q) = (%q, %q, %v)", q, sess, pane, ok)
	}
	if _, _, ok := ParseHerdrAddr("t10"); ok {
		t.Fatalf("expected hc address t10 not to parse as herdr addr")
	}

	cases := []struct {
		sock string
		want string
	}{
		{"/Users/dev/.config/herdr/herdr.sock", "default"},
		{"/Users/dev/.config/herdr/sessions/huddle2-e2e/herdr.sock", "huddle2-e2e"},
		{"/tmp/other.sock", ""},
		{"", ""},
	}
	for _, tc := range cases {
		if got := ParseHerdrSessionFromSocket(tc.sock); got != tc.want {
			t.Errorf("ParseHerdrSessionFromSocket(%q) = %q, want %q", tc.sock, got, tc.want)
		}
	}
}
