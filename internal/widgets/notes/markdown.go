package notes

import (
	"bytes"
	"errors"
	"fmt"
	"html/template"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	extast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// Ohne html.WithUnsafe lässt goldmark eingebettetes HTML weg und entfernt
// gefährliche Adressen wie javascript:. Nur deshalb darf renderMarkdown das
// Ergebnis als template.HTML ausgeben.
var markdown = goldmark.New(
	goldmark.WithExtensions(extension.GFM), // Tabellen, Aufgabenlisten, nackte Links
	goldmark.WithParserOptions(parser.WithInlineParsers(util.Prioritized(markParser{}, 500))),
	goldmark.WithRendererOptions(
		html.WithHardWraps(),
		// Die kleinere Zahl hat Vorrang vor der Ausgabe aus extension.GFM.
		renderer.WithNodeRenderers(util.Prioritized(nodeRenderer{}, 100)),
	),
)

func renderMarkdown(source string) (template.HTML, error) {
	src := []byte(source)
	doc := markdown.Parser().Parse(text.NewReader(src))
	for i, box := range taskBoxes(doc) {
		box.SetAttributeString(taskAttribute, i)
	}
	var out strings.Builder
	err := markdown.Renderer().Render(&out, src, doc)
	return template.HTML(out.String()), err
}

// taskAttribute trägt die laufende Nummer eines Hakens innerhalb der Notiz.
const taskAttribute = "task"

func taskBoxes(doc ast.Node) []*extast.TaskCheckBox {
	var boxes []*extast.TaskCheckBox
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if box, ok := n.(*extast.TaskCheckBox); ok && entering {
			boxes = append(boxes, box)
		}
		return ast.WalkContinue, nil
	})
	return boxes
}

var errNoTask = errors.New("diesen Haken gibt es nicht")

// setTask setzt oder löscht den Haken mit der Nummer index im Markdown-Text.
func setTask(source string, index int, checked bool) (string, error) {
	src := []byte(source)
	boxes := taskBoxes(markdown.Parser().Parse(text.NewReader(src)))
	if index < 0 || index >= len(boxes) {
		return "", errNoTask
	}
	// Ein Haken steht immer ganz am Anfang seines Textblocks: "[ ] ".
	pos := boxes[index].Parent().Lines().At(0).Start
	if !bytes.HasPrefix(src[pos:], []byte("[")) || len(src) < pos+3 || src[pos+2] != ']' {
		return "", errNoTask
	}
	src[pos+1] = ' '
	if checked {
		src[pos+1] = 'x'
	}
	return string(src), nil
}

// markNode ist markierter Text: ==so==.
type markNode struct{ ast.BaseInline }

var kindMark = ast.NewNodeKind("Mark")

func (*markNode) Kind() ast.NodeKind { return kindMark }

func (n *markNode) Dump(source []byte, level int) { ast.DumpHelper(n, source, level, nil, nil) }

// markParser erkennt ==markierten Text==, aufgebaut wie das Durchstreichen in
// goldmark.
type markParser struct{}

func (markParser) IsDelimiter(b byte) bool { return b == '=' }

func (markParser) CanOpenCloser(opener, closer *parser.Delimiter) bool {
	return opener.Char == closer.Char
}

func (markParser) OnMatch(int) ast.Node { return &markNode{} }

func (markParser) Trigger() []byte { return []byte{'='} }

func (p markParser) Parse(_ ast.Node, block text.Reader, pc parser.Context) ast.Node {
	before := block.PrecendingCharacter()
	line, segment := block.PeekLine()
	node := parser.ScanDelimiter(line, before, 2, p)
	if node == nil || node.OriginalLength != 2 || before == '=' {
		return nil
	}
	node.Segment = segment.WithStop(segment.Start + node.OriginalLength)
	block.Advance(node.OriginalLength)
	pc.PushDelimiter(node)
	return node
}

type nodeRenderer struct{}

func (nodeRenderer) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(kindMark, func(w util.BufWriter, _ []byte, _ ast.Node, entering bool) (ast.WalkStatus, error) {
		if entering {
			_, _ = w.WriteString("<mark>")
		} else {
			_, _ = w.WriteString("</mark>")
		}
		return ast.WalkContinue, nil
	})
	// Anders als in goldmark sind die Haken anklickbar; notes.js speichert sie.
	reg.Register(extast.KindTaskCheckBox, func(w util.BufWriter, _ []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
		if entering {
			index, _ := n.AttributeString(taskAttribute)
			checked := ""
			if n.(*extast.TaskCheckBox).IsChecked {
				checked = " checked"
			}
			_, _ = fmt.Fprintf(w, `<input type="checkbox" data-task="%d" aria-label="erledigt"%s> `, index, checked)
		}
		return ast.WalkContinue, nil
	})
}
