package decisions

import (
	"strings"
	"testing"
)

func TestDecisionSectionBoundaries(t *testing.T) {
	t.Parallel()
	for _, nl := range []string{"\n", "\r\n", "\r"} {
		for _, prefix := range []string{"~~~text\n## Choices\n~~~", "<!--\n## Choices\n-->", "<pre>\n## Choices\n</pre>", "> ## Choices", "- item\n  ## Choices", "- ~~~\n  ## Choices\n  ~~~", "    ## Choices", "<div>\n## Choices\n</div>"} {
			for _, suffix := range []string{"## Next\nKeep", "# Next\nKeep", "Another\nheading\n---\nKeep", "Next\n===\nKeep", "##\nKeep", ""} {
				convert := func(s string) string { return strings.ReplaceAll(s, "\n", nl) }
				start := convert("Résumé 📘\n\n" + prefix + "\n\nOutside.\n\n")
				heading := convert("  ## Choices ###  \n")
				content := convert("- Use α.\n\n### Detail\nKeep.\n\n")
				body := start + heading + content + convert(suffix)
				s, err := DecisionSection(body, "Choices")
				if err != nil || s == nil || s.Level != 2 || s.Start != len(start) || s.Content != len(start+heading) || s.End != len(start+heading+content) {
					t.Fatalf("%q => %+v %v", body, s, err)
				}
			}
		}
	}
	s, err := DecisionSection("Choices\n=======\n- One\n", "Choices")
	if err != nil || s == nil || s.Content != len("Choices\n=======\n") {
		t.Fatal(s, err)
	}
	for _, body := range []string{"## Choices\n## Choices", "## Choices\n### choices", "~~~example", "<!-- start", "<pre>", "<?", "<![CDATA["} {
		if _, err := DecisionSection(body, "Choices"); err == nil {
			t.Fatal("ambiguous or unclosed", body)
		}
	}
	for _, body := range []string{"", "## Choices extended", "## Choices#", "### Different", "## end-of-record", "- ~~~\n  example\n  ~~~\n"} {
		if s, err := DecisionSection(body, "Choices"); err != nil || s != nil {
			t.Fatal(body, s, err)
		}
	}
}
