package names

import "testing"

func TestNFCAndFold(t *testing.T) {
	nfd := "Grüsse.txt" // ü as u + combining diaeresis
	if NFC(nfd) != "Grüsse.txt" {
		t.Fatal("NFC")
	}
	if Fold("Angebot.DOCX") != Fold("angebot.docx") || Fold(nfd) != Fold("grüsse.TXT") {
		t.Fatal("fold")
	}
}

func TestClean(t *testing.T) {
	for in, want := range map[string]string{"/Brand/A.txt": "Brand/A.txt", "Brand//A.txt/": "Brand/A.txt", `Brand\A.txt`: "Brand/A.txt", "": "", "/": ""} {
		if got, ok := Clean(in); !ok || got != want {
			t.Errorf("%q: %q %v", in, got, ok)
		}
	}
	if _, ok := Clean("../etc"); ok {
		t.Fatal("escape allowed")
	}
}

func TestReservedScratchSide(t *testing.T) {
	for _, n := range []string{"CON", "nul.txt", "a.", "b ", "x:y"} {
		if !Reserved(n) {
			t.Errorf("%q not reserved", n)
		}
	}
	if Reserved("Angebot.docx") {
		t.Fatal("normal name reserved")
	}
	for _, n := range []string{"~$Angebot.docx", ".~lock.A.odt#", "x.tmp", ".DS_Store", "._A", "a.swp", "Thumbs.db"} {
		if !Scratch(n) {
			t.Errorf("%q not scratch", n)
		}
	}
	if Side("Brand/Angebot.docx", "remote") != "Brand/Angebot (remote).docx" || !IsSide("Brand/Angebot (meine).docx") || IsSide("Brand/Angebot.docx") {
		t.Fatal("side names")
	}
}

func FuzzFoldStable(f *testing.F) {
	f.Add("Angebot.docx")
	f.Add("Grüsse")
	f.Fuzz(func(t *testing.T, s string) {
		if Fold(Fold(s)) != Fold(s) {
			t.Fatalf("fold not idempotent for %q", s)
		}
		if Fold(NFC(s)) != Fold(s) {
			t.Fatalf("fold depends on normal form for %q", s)
		}
	})
}
