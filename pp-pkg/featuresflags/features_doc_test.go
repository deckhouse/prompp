package featuresflags

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/grafana/regexp"
	"github.com/stretchr/testify/require"
)

const (
	// parserSourceFile is the file with the applyFeature function.
	parserSourceFile = "features_flags.go"

	// applyFeatureFuncName is the function whose switch lists the feature options.
	applyFeatureFuncName = "applyFeature"
)

// featuresDocFile is the document that must describe each feature option.
var featuresDocFile = filepath.Join("..", "..", "docs", "prompp_feature_flags.md")

// documentedOptionRe matches the heading of one option in the document.
var documentedOptionRe = regexp.MustCompile("(?m)^### `([a-z0-9_]+)`[ \t\r]*$")

// TestFeaturesAreDocumented fails when applyFeature knows an option that the document does not describe.
// The check has one direction: the document describes more than one release line,
// so it can name options that this parser does not know.
func TestFeaturesAreDocumented(t *testing.T) {
	// Arrange
	options := parserOptions(t)
	doc, err := os.ReadFile(featuresDocFile)
	require.NoError(t, err)

	// Act
	documented := make(map[string]struct{})
	for _, match := range documentedOptionRe.FindAllSubmatch(doc, -1) {
		documented[string(match[1])] = struct{}{}
	}

	// Assert
	require.NotEmpty(t, options)
	for _, option := range options {
		require.Containsf(
			t, documented, option,
			"add a \"### `%s`\" section to docs/prompp_feature_flags.md", option,
		)
	}
}

// parserOptions returns the option names from the case labels of the switch in applyFeature.
func parserOptions(t *testing.T) []string {
	t.Helper()

	file, err := parser.ParseFile(token.NewFileSet(), parserSourceFile, nil, parser.SkipObjectResolution)
	require.NoError(t, err)

	var options []string
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != applyFeatureFuncName {
			continue
		}

		ast.Inspect(fn.Body, func(node ast.Node) bool {
			clause, isClause := node.(*ast.CaseClause)
			if !isClause {
				return true
			}

			for _, expr := range clause.List {
				lit, isLit := expr.(*ast.BasicLit)
				require.Truef(t, isLit && lit.Kind == token.STRING, "case label is not a string literal")

				option, errUnquote := strconv.Unquote(lit.Value)
				require.NoError(t, errUnquote)
				options = append(options, option)
			}

			return true
		})
	}

	return options
}
