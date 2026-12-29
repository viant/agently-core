package loader

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/viant/afs"
	meta "github.com/viant/agently-core/workspace/service/meta"
)

func TestAgentSkillRetentionSelectorsLoadFromNativeFormats(t *testing.T) {
	for _, format := range []string{"yaml", "md"} {
		for _, selectors := range []string{"review", "[review, audit, review]"} {
			t.Run(format+selectors, func(t *testing.T) {
				root := t.TempDir()
				require.NoError(t, os.Mkdir(filepath.Join(root, "agents"), 0700))
				raw := "id: reviewer\nskills: [review]\nskillsAlwaysInclude: " + selectors + "\n"
				if format == "md" {
					raw = "---\n" + raw + "---\nReview synthetic records.\n"
				}
				require.NoError(t, os.WriteFile(filepath.Join(root, "agents", "reviewer."+format), []byte(raw), 0600))
				loader := New(WithMetaService(meta.New(afs.New(), root)))
				loaded, err := loader.Load(context.Background(), "reviewer")
				require.NoError(t, err)
				expected := []string{"review"}
				if selectors != "review" {
					expected = []string{"audit", "review"}
				}
				require.Equal(t, expected, loaded.SkillsAlwaysInclude)
				require.Equal(t, []string{"review"}, loaded.Skills, "retention never expands visibility")
				document, err := DecodeDocument(context.Background(), "agent://example/reviewer", []byte(raw))
				require.NoError(t, err)
				require.Equal(t, expected, document.SkillsAlwaysInclude)
			})
		}
	}
}
func TestAgentSkillRetentionRejectsInvalidShape(t *testing.T) {
	_, err := DecodeDocument(context.Background(), "agent://example/reviewer", []byte("id: reviewer\nskillsAlwaysInclude: {review: true}\n"))
	require.ErrorContains(t, err, "skillsAlwaysInclude")
}

func TestAgentToolRetentionLoadsFromNativeFormats(t *testing.T) {
	for _, format := range []string{"yaml", "md"} {
		t.Run(format, func(t *testing.T) {
			root := t.TempDir()
			require.NoError(t, os.Mkdir(filepath.Join(root, "agents"), 0700))
			raw := `id: reviewer
tool:
  items:
    - {name: 'catalog:read', alwaysInclude: true}
    - {name: 'catalog:describe', tier: critical}
    - {name: 'catalog:archive', tier: onDemand, alwaysInclude: false}
    - 'catalog:other'
`
			if format == "md" {
				raw = "---\n" + raw + "---\nReview synthetic records.\n"
			}
			require.NoError(t, os.WriteFile(filepath.Join(root, "agents", "reviewer."+format), []byte(raw), 0600))
			service := New(WithMetaService(meta.New(afs.New(), root)))
			got, err := service.Load(context.Background(), "reviewer")
			require.NoError(t, err)
			require.Len(t, got.Tool.Items, 4)
			require.True(t, got.Tool.Items[0].AlwaysInclude)
			require.EqualValues(t, "critical", got.Tool.Items[1].Tier)
			require.EqualValues(t, "onDemand", got.Tool.Items[2].Tier)
			require.False(t, got.Tool.Items[2].AlwaysInclude)
			require.False(t, got.Tool.Items[3].AlwaysInclude)
			require.Empty(t, got.Tool.Items[3].Tier)
			doc, err := DecodeDocument(context.Background(), "agent://example/reviewer", []byte(raw))
			require.NoError(t, err)
			require.Equal(t, got.Tool.Items, doc.Tool.Items)
		})
	}
}

func TestAgentToolRetentionInvalidRule(t *testing.T) {
	for _, rule := range []string{"alwaysInclude: [read]", "tier: [critical]"} {
		_, err := DecodeDocument(context.Background(), "agent://example/reviewer", []byte("id: reviewer\ntool:\n  items:\n    - {name: 'catalog:read', "+rule+"}\n"))
		require.Error(t, err, rule)
	}
}
