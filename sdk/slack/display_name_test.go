package slack

import (
	"slices"
	"strings"
	"testing"
)

func TestDisplayNameIsPlainTextInResponseLinks(t *testing.T) {
	for _, tc := range []struct {
		name, displayName, label string
	}{
		{"neutral", "", "View full response"},
		{"blank", " \t\n ", "View full response"},
		{"named", "  Example assistant ą🙂 \t", "View full response in Example assistant ą🙂"},
		{"brackets", "Example ](https://example.org/other)[", `View full response in Example \](https://example.org/other)\[`},
		{"backslash", `Example\team`, `View full response in Example\\team`},
		{"formatting", "Example *bold* _name_ `code` ~~strike~~ !", "View full response in Example \\*bold\\* \\_name\\_ \\`code\\` \\~\\~strike\\~\\~ \\!"},
		{"html", "Example <name> &amp;", "View full response in Example &lt;name&gt; &amp;amp;"},
		{"line_breaks", "Example\r\nassistant", "View full response in Example&#13;&#10;assistant"},
	} {
		for _, mode := range []ResponseMode{"", ResponseRaw, ResponseCLICompatible, ResponseSummary, ResponseNormalizedSummary, ResponseReportText} {
			t.Run(tc.name+"/"+string(mode), func(t *testing.T) {
				const content = "Public **Markdown**."
				got, err := PresentResponse(ResponseInput{DisplayName: tc.displayName, ConversationURL: " \t" + sampleURL + "\n", Content: content, Mode: mode})
				want := "[" + tc.label + "](" + sampleURL + ")\n\n" + content
				if err != nil || got.Text != want || len(got.Diagnostics) != 0 {
					t.Fatalf("got %+v, %v; want %q", got, err, want)
				}
				withoutURL, err := PresentResponse(ResponseInput{DisplayName: tc.displayName, Content: content, Mode: mode})
				if err != nil || withoutURL.Text != content || len(withoutURL.Diagnostics) != 0 {
					t.Fatalf("name created a link without a URL: %+v, %v", withoutURL, err)
				}
			})
		}
	}
}

func TestDisplayNameAndURLOnlyChangePresentationCopy(t *testing.T) {
	for _, tc := range []struct {
		name, displayName, url, omitted, incomplete string
	}{
		{"neutral", "", sampleURL, additionalNotice, interactiveNotice},
		{"blank", " \n\t ", sampleURL, additionalNotice, interactiveNotice},
		{"named", "Example assistant", sampleURL,
			"Additional interactive content is available in Example assistant.",
			"Some content could not be presented here. View the full response in Example assistant."},
		{"neutral_missing_url", "", "", additionalNoticeWithoutURL, interactiveNoticeWithoutURL},
		{"blank_missing_url", " \n\t ", "", additionalNoticeWithoutURL, interactiveNoticeWithoutURL},
		{"named_missing_url", "Example assistant", "",
			"Some interactive content from Example assistant could not be presented in Slack.",
			"Some content from Example assistant could not be presented in Slack."},
		{"named_blank_url", "Example assistant", " \n\t ",
			"Some interactive content from Example assistant could not be presented in Slack.",
			"Some content from Example assistant could not be presented in Slack."},
		{"escaped_name", "[Example] & *team*", sampleURL,
			`Additional interactive content is available in \[Example\] &amp; \*team\*.`,
			`Some content could not be presented here. View the full response in \[Example\] &amp; \*team\*.`},
	} {
		for _, mode := range []ResponseMode{ResponseCLICompatible, ResponseSummary, ResponseNormalizedSummary, ResponseReportText} {
			for _, content := range []struct{ name, rich, notice string }{
				{"omitted", "```forge-ui\n{\"view\":\"example\"}\n```", tc.omitted},
				{"incomplete", "```forge-report\nSYNTHETIC_RAW_MARKER", tc.incomplete},
			} {
				t.Run(tc.name+"/"+string(mode)+"/"+content.name, func(t *testing.T) {
					input := ResponseInput{Mode: mode, Content: "Public prose.\n" + content.rich, DisplayName: tc.displayName, ConversationURL: tc.url}
					got, err := PresentResponse(input)
					if err != nil {
						t.Fatal(err)
					}
					if !strings.HasSuffix(got.Text, content.notice) || strings.Count(got.Text, content.notice) != 1 || strings.Count(got.Text, "Public prose.") != 1 || strings.Contains(got.Text, "SYNTHETIC_RAW_MARKER") {
						t.Fatalf("incorrect presentation: %+v; want notice %q", got, content.notice)
					}
					if strings.TrimSpace(tc.url) == "" && (strings.Contains(got.Text, "full response") || strings.Contains(got.Text, "available in")) {
						t.Fatal("notice advertised an external response without a URL")
					}
					input.DisplayName = ""
					baseline, err := PresentResponse(input)
					if err != nil || len(got.Diagnostics) == 0 || !slices.Equal(got.Diagnostics, baseline.Diagnostics) {
						t.Fatalf("name changed native diagnostics: %+v, %+v, %v", got, baseline, err)
					}
				})
			}
		}
	}
}
