package fusefront

import "testing"

func TestNamesThatStayHere(t *testing.T) {
	for name, want := range map[string]bool{
		".~lock.report.odt#": true, "~$report.docx": true,
		"report.odt": false, ".~lock.report.odt": false, "~report.docx": false, "a~$b": false,
		// rsync writes a file under such a name first.
		"._config.yml.Xa81kd": false, ".report.odt.Xa81kd": false,
	} {
		if IsKept(name) != want {
			t.Errorf("%s: got %v", name, !want)
		}
	}
}
