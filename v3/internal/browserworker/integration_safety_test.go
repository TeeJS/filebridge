package browserworker

import "testing"

func TestCanonicalUnicodeDuplicateNamesAreRejected(t *testing.T) {
	_, _, err := runScript(t, crawlTask(), phase("starting"), itemStart(alpha), fileStaged(alpha, "é.zip", stagedPath), fileStaged(alpha, "e\u0301.zip", testTask+"/i0001-f002"), itemDone(alpha, stagedPath, testTask+"/i0001-f002"), endOK())
	if err == nil {
		t.Fatal("canonically equivalent filenames escaped duplicate detection")
	}
}
