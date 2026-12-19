package value

import "testing"

func TestStructuredReportExactNativeRepresentations(t *testing.T) {
	t.Parallel()
	raw := `{"complete":true,"findings":[],"evidence":[],"scope":"exact","n":9007199254740993}`
	plain, err := StructuredReport(raw)
	if err != nil {
		t.Fatal(err)
	}
	fenced := "```json\n" + raw + "\n```"
	report, err := StructuredReport(fenced)
	if err != nil || !Equal(plain, report) {
		t.Fatal("native representations differ", report, err)
	}
	for _, invalid := range []string{"prose\n" + fenced, fenced + "\nprose", "```json\n" + raw, "```\n" + raw + "\n```", `{"complete":true,"findings":[],"evidence":null}`, `{"complete":"true","findings":[],"evidence":[]}`, raw + raw} {
		if _, err := StructuredReport(invalid); err == nil {
			t.Fatal("malformed native representation accepted", invalid)
		}
	}
}
