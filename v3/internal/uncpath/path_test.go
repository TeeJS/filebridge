package uncpath

import "testing"

func TestParse(t *testing.T) {
	for text, want := range map[string]string{
		`\\tower\media\STL files`:         `\\tower\media\STL files`,
		` //tower/media/STL files/ `:      `\\tower\media\STL files`,
		`\\10.0.0.5\backup$`:              `\\10.0.0.5\backup$`,
		`\\nas.example.lan\a\b\c\`:        `\\nas.example.lan\a\b\c`,
		`\\MY_PC\Users\T.J\Über & more 1`: `\\MY_PC\Users\T.J\Über & more 1`,
	} {
		if got, err := Parse(text); err != nil || got.String() != want {
			t.Errorf("%q gave %q, %v", text, got, err)
		}
	}
	for _, text := range []string{"", `\\tower`, `\\tower\`, `C:\files`, `/mnt/user/media`, `\\tower\media\..\secret`, `\\tower\\media`, `\\user:pw@tower\media`, `\\tower:445\media`, `\\tower\media\a*`, "https://tower/media"} {
		if got, err := Parse(text); err == nil {
			t.Errorf("accepted %q as %q", text, got)
		}
	}
}
