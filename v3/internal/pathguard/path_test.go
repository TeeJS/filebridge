package pathguard

import "testing"

func TestPortableBoundary(t *testing.T) {
	for _, name := range []string{"", "/tmp/a", "../outside", "a/../b", "a//b", "a/./b", `C:\outside`, `a\b`, "a.", "a ", "a/NUL.txt", "COM1", "a:b", "a\x00b", ".filebridge3-intent.part", "x/CONOUT$"} {
		t.Run(name, func(t *testing.T) {
			if Relative(name) == nil {
				t.Fatalf("accepted unsafe path %q", name)
			}
		})
	}
	for _, name := range []string{"2026/December/model.stl", "models/Star Wars Blasters Weapons.zip", "COM10.txt", "雪/模型.3mf"} {
		if err := Relative(name); err != nil {
			t.Errorf("rejected %q: %v", name, err)
		}
	}
}

func TestDriveMapping(t *testing.T) {
	for source, want := range map[string]string{"Star Wars Blasters/Weapons": "Star Wars Blasters Weapons", "1:6 Scale": "1 6 Scale", "a??b": "a  b", "...": "_", "a. ": "a"} {
		if got := DriveName(source); got != want {
			t.Errorf("DriveName(%q) = %q, want %q", source, got, want)
		}
	}
}

func TestRecoveryNamesAndPortableUnicodeCollisions(t *testing.T) {
	for _, name := range []string{"model.stl.~fsync-old", "nested/model.stl.~FSYNC-DL"} {
		if Relative(name) == nil {
			t.Fatalf("could overwrite a legacy recovery file: %s", name)
		}
	}
	if CollisionKey("e\u0301.zip") != CollisionKey("é.zip") || CollisionKey("Straße.stl") != CollisionKey("STRASSE.stl") {
		t.Fatal("portable Unicode collision key is inconsistent")
	}
}
