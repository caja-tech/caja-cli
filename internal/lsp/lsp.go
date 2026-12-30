package lsp

import (
	"caja-cli/internal/lsp/posmap"
	"caja-cli/internal/pipeline/analyzer"
	"caja-cli/internal/pipeline/analyzer/symbol"
	"caja-cli/internal/pipeline/ast"
	"caja-cli/internal/pipeline/environment"
	"caja-cli/internal/pipeline/lexer"
	"caja-cli/internal/pipeline/parser"
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sync"

	"github.com/owenrumney/go-lsp/document"
	"github.com/owenrumney/go-lsp/lsp"
	"github.com/owenrumney/go-lsp/server"
)

var (
	lsName    = "caja-lsp"
	serverVer string
)

type DocumentState struct {
	Prog     *ast.Program
	Analyzer *analyzer.Analyzer
}

type CajaHandler struct {
	docs   *document.Store
	client *server.Client

	mu       sync.RWMutex
	workers  map[lsp.DocumentURI]chan context.Context
	cancels  map[lsp.DocumentURI]context.CancelFunc
	astCache map[lsp.DocumentURI]*DocumentState

	// index is what the server knows about files the editor has not opened: what each
	// declares, and which files import which.
	index *workspaceIndex
}

func NewCajaHandler() *CajaHandler {
	return &CajaHandler{
		docs:     document.NewStore(),
		workers:  make(map[lsp.DocumentURI]chan context.Context),
		cancels:  make(map[lsp.DocumentURI]context.CancelFunc),
		astCache: make(map[lsp.DocumentURI]*DocumentState),
		index:    newWorkspaceIndex(),
	}
}

func Run(version string) error {
	serverVer = version

	h := NewCajaHandler()
	srv := server.NewServer(h)

	return srv.Run(context.Background(), server.RunStdio())
}

func (h *CajaHandler) Initialize(_ context.Context, params *lsp.InitializeParams) (*lsp.InitializeResult, error) {
	if params != nil {
		h.index.setRoots(params)
		// Scanning happens in the background: a large workspace takes long enough that
		// blocking initialize would leave the editor waiting before it can send anything.
		go h.index.scan()
	}

	return &lsp.InitializeResult{
		ServerInfo: &lsp.ServerInfo{
			Name:    lsName,
			Version: serverVer,
		},
		Capabilities: lsp.ServerCapabilities{
			CompletionProvider: &lsp.CompletionOptions{
				TriggerCharacters: []string{".", "a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l", "m", "n", "o", "p", "q", "r", "s", "t", "u", "v", "w", "x", "y", "z", "A", "B", "C", "D", "E", "F", "G", "H", "I", "J", "K", "L", "M", "N", "O", "P", "Q", "R", "S", "T", "U", "V", "W", "X", "Y", "Z"},
			},
			// Every other capability is derived by the go-lsp server from the interfaces
			// this handler satisfies. Semantic tokens are the exception: the legend names
			// the token types and modifiers this server emits, and only the server knows
			// them, so it has to be stated here.
			SemanticTokensProvider: &lsp.SemanticTokensOptions{
				Legend: semanticLegend(),
				Full:   &lsp.SemanticTokensFull{},
			},
		},
	}, nil
}

func (h *CajaHandler) Shutdown(_ context.Context) error {
	return nil
}

func (h *CajaHandler) SetClient(client *server.Client) {
	h.client = client
}

func (h *CajaHandler) DidOpen(_ context.Context, params *lsp.DidOpenTextDocumentParams) error {
	h.mu.Lock()
	_, err := h.docs.Open(params)
	if err == nil {
		uri := params.TextDocument.URI
		if _, exists := h.workers[uri]; !exists {
			ch := make(chan context.Context, 1)
			h.workers[uri] = ch
			go h.documentWorkerLoop(uri, ch)
		}

		h.queueValidationLocked(uri)
	}
	h.mu.Unlock()
	return err
}

func (h *CajaHandler) DidChange(_ context.Context, params *lsp.DidChangeTextDocumentParams) error {
	h.mu.Lock()
	_, err := h.docs.Change(params)
	if err == nil {
		uri := params.TextDocument.URI
		if _, running := h.workers[uri]; running {
			h.queueValidationLocked(uri)
		}
	}
	h.mu.Unlock()
	return err
}

func (h *CajaHandler) DidClose(_ context.Context, params *lsp.DidCloseTextDocumentParams) error {
	h.mu.Lock()
	uri := params.TextDocument.URI
	h.docs.Close(params)

	if cancel, ok := h.cancels[uri]; ok {
		cancel()
		delete(h.cancels, uri)
	}

	if ch, ok := h.workers[uri]; ok {
		close(ch)
		delete(h.workers, uri)
	}
	delete(h.astCache, uri)
	h.mu.Unlock()
	return nil
}

// queueValidationLocked schedules a fresh validation of a document, cancelling any pass
// already in flight. The worker channel holds one context: a pending request is dropped
// in favour of the newer one, so a burst of keystrokes costs one analysis, not a queue of
// stale ones. Callers hold h.mu.
func (h *CajaHandler) queueValidationLocked(uri lsp.DocumentURI) {
	ch, running := h.workers[uri]
	if !running {
		return
	}

	if cancel, ok := h.cancels[uri]; ok {
		cancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	h.cancels[uri] = cancel

	select {
	case <-ch: // drop the superseded request
	default:
	}
	ch <- ctx
}

// requestValidation is queueValidationLocked for callers that do not already hold the
// lock, such as the file-change notifications.
func (h *CajaHandler) requestValidation(uri lsp.DocumentURI) {
	h.mu.Lock()
	h.queueValidationLocked(uri)
	h.mu.Unlock()
}

// pathToURI builds a file URI from an on-disk path, escaping it properly. Concatenating
// "file://" with a path breaks on spaces and non-ASCII characters.
func pathToURI(path string) lsp.DocumentURI {
	if path == "" {
		return ""
	}
	u := url.URL{Scheme: "file", Path: path}
	return lsp.DocumentURI(u.String())
}

func (h *CajaHandler) documentWorkerLoop(uri lsp.DocumentURI, ch chan context.Context) {
	for ctx := range ch {
		h.safeValidate(ctx, uri)
	}
}

// safeValidate runs one validation pass with panic recovery scoped to this iteration, so
// a parser or analyzer panic on half-typed source costs a single stale pass rather than
// the whole worker. This goroutine sits outside the go-lsp transport's own recover, so
// without this an uncaught panic here takes down the entire language server process.
func (h *CajaHandler) safeValidate(ctx context.Context, uri lsp.DocumentURI) {
	defer recoverWorker("validateDocument", uri)
	h.validateDocument(ctx, string(uri))
}

func (h *CajaHandler) validateDocument(ctx context.Context, uri string) {
	h.mu.RLock()
	text, ok := h.docs.Text(lsp.DocumentURI(uri))
	h.mu.RUnlock()

	if !ok {
		return
	}

	ix := posmap.New(text)

	tknzr := lexer.New(text)
	p := parser.New(tknzr)
	prog := p.WithContext(ctx).Parse()
	if prog == nil {
		return
	}

	diagnostics := make([]lsp.Diagnostic, 0)
	for _, err := range p.DiagnosticErrors() {
		diagnostics = append(diagnostics, toLSPDiagnostic(ix, err))
	}

	filePath := uriToPath(uri)
	globalEnv := environment.NewEnvironment(filepath.Dir(filePath), filePath, false)

	a := analyzer.New(globalEnv)
	a.WithContext(ctx).Run(prog)
	if ctx.Err() != nil {
		return
	}

	// Semantic errors are reported only when the file parsed. A broken parse produces
	// cascading nonsense downstream, and burying the one real syntax error under it helps
	// nobody. Analysis still runs, because hover and completion work off its symbol table.
	if !p.HasErrors() {
		for _, err := range a.DiagnosticErrors() {
			if err.File != "" {
				continue // Its place is in a module. The import has an error too.
			}
			diagnostics = append(diagnostics, toLSPDiagnostic(ix, err))
		}
	}

	// Join the dependency graph, so an open file participates even if it was created
	// after the workspace scan.
	h.indexOpenDocument(filePath, prog)

	// Safely cache the AST and Analyzer
	h.mu.Lock()
	h.astCache[lsp.DocumentURI(uri)] = &DocumentState{
		Prog:     prog,
		Analyzer: a,
	}
	h.mu.Unlock()

	if h.client != nil {
		_ = h.client.PublishDiagnostics(context.Background(), &lsp.PublishDiagnosticsParams{
			URI:         lsp.DocumentURI(uri),
			Diagnostics: diagnostics,
		})
	}
}

func toLSPDiagnostic(ix *posmap.LineIndex, err ast.DiagnosticError) lsp.Diagnostic {
	severity := lsp.SeverityError

	return lsp.Diagnostic{
		Range:    ix.TokenRange(err.Token),
		Severity: &severity,
		// A stable code lets clients group, filter and search diagnostics, and it is what
		// a quick fix keys off. It is derived from the message's own taxonomy prefix
		// rather than threaded through the 200-plus sites that report one.
		Code:    diagnosticCode(err.Message),
		Source:  lsName,
		Message: err.Message,
	}
}

// indexFor returns the coordinate index for a document, falling back to reading the file
// from disk. The fallback matters for go-to-definition, which routinely targets a module
// the editor has never opened — without it, a cross-file jump would land using the
// *source* file's line lengths to interpret the *target* file's token columns.
func (h *CajaHandler) indexFor(uri lsp.DocumentURI) *posmap.LineIndex {
	h.mu.RLock()
	text, ok := h.docs.Text(uri)
	h.mu.RUnlock()

	if !ok {
		data, err := os.ReadFile(uriToPath(string(uri)))
		if err != nil {
			return posmap.New("")
		}
		text = string(data)
	}
	return posmap.New(text)
}

func (h *CajaHandler) Hover(_ context.Context, params *lsp.HoverParams) (res *lsp.Hover, err error) {
	defer recoverInto("hover", params.TextDocument.URI, &res, &err)

	h.mu.RLock()
	state, ok := h.astCache[params.TextDocument.URI]
	h.mu.RUnlock()

	if !ok || state == nil || state.Prog == nil || state.Analyzer == nil {
		return nil, nil
	}
	prog := state.Prog
	a := state.Analyzer

	byteCol := h.indexFor(params.TextDocument.URI).ByteColumn(params.Position)
	node := FindNodeAtPosition(prog, params.Position.Line, byteCol)
	if node == nil {
		return nil, nil
	}

	sym, ok := a.GetSymbol(node)
	if !ok {
		return nil, nil
	}

	text := sym.String()
	if function, ok := sym.(*symbol.FunctionSymbol); ok {
		text = function.Signature(a.FunctionOf(node))
	}
	markdown := "```caja\n" + text + "\n```"

	return &lsp.Hover{
		Contents: lsp.NewHoverContents(lsp.Markdown, markdown),
	}, nil
}

func (h *CajaHandler) Definition(_ context.Context, params *lsp.DefinitionParams) (res []lsp.Location, err error) {
	defer recoverInto("definition", params.TextDocument.URI, &res, &err)

	h.mu.RLock()
	state, ok := h.astCache[params.TextDocument.URI]
	h.mu.RUnlock()

	if !ok || state == nil || state.Prog == nil || state.Analyzer == nil {
		return nil, nil
	}
	prog := state.Prog
	a := state.Analyzer

	filePath := uriToPath(string(params.TextDocument.URI))
	baseDir := filepath.Dir(filePath)

	byteCol := h.indexFor(params.TextDocument.URI).ByteColumn(params.Position)
	node := FindNodeAtPosition(prog, params.Position.Line, byteCol)
	if node == nil {
		return nil, nil
	}

	defToken, defFile, ok := a.GetDefinition(node)
	if !ok || defToken.Line == 0 {
		return nil, nil
	}

	line := defToken.Line - 1
	col := defToken.Column - 1
	length := len(defToken.Literal)
	if length == 0 {
		length = 1
	}

	targetURI := params.TextDocument.URI
	if defFile != "" {
		if path, ok := a.GlobalEnv().ModuleFilePaths[defFile]; ok {
			defFile = path
		} else if !filepath.IsAbs(defFile) {
			defFile = filepath.Join(baseDir, defFile+".caja")
		}
		targetURI = lsp.DocumentURI("file://" + defFile)
	}

	loc := lsp.Location{
		URI: targetURI,
		Range: lsp.Range{
			Start: lsp.Position{Line: line, Character: col},
			End:   lsp.Position{Line: line, Character: col + length},
		},
	}

	return []lsp.Location{loc}, nil
}

func uriToPath(uri string) string {
	u, err := url.Parse(uri)
	if err != nil {
		return ""
	}
	return u.Path
}

// SignatureHelp provides signature information for a function call at the cursor position.
func (h *CajaHandler) SignatureHelp(_ context.Context, params *lsp.SignatureHelpParams) (res *lsp.SignatureHelp, err error) {
	defer recoverInto("signatureHelp", params.TextDocument.URI, &res, &err)

	h.mu.RLock()
	state, stateOk := h.astCache[params.TextDocument.URI]
	text, textOk := h.docs.Text(params.TextDocument.URI)
	h.mu.RUnlock()

	if !stateOk || state == nil || state.Prog == nil || state.Analyzer == nil {
		return nil, nil
	}
	if !textOk {
		return nil, fmt.Errorf("document not found: %s", params.TextDocument.URI)
	}
	prog := state.Prog
	a := state.Analyzer

	sigByteCol := h.indexFor(params.TextDocument.URI).ByteColumn(params.Position)
	callExpr := FindCallExpressionAtPosition(prog, params.Position.Line, sigByteCol)
	if callExpr == nil {
		return nil, nil
	}

	sym, _ := a.GetSymbol(callExpr.Function)

	if prop, ok := callExpr.Function.(*ast.PropertyExpression); ok {
		if objIdent, ok := prop.Object.(*ast.Identifier); ok {
			modName := objIdent.Value
			if symbols, _, ok := symbol.GetStandardModule(modName); ok {
				if symObj, exists := symbols[prop.Property.Value]; exists {
					sym = symObj
				}
			}
		}
	}

	// A bare call to a wildcard- or named-imported builtin (`push(...)` rather
	// than `array.push(...)`) resolves from nodeSymbols once analysis has
	// completed; this covers the buffer-mid-edit case where it has not.
	if ident, ok := callExpr.Function.(*ast.Identifier); ok && sym == nil {
		if modName := a.GetImportedModule(ident); modName != "" {
			if symbols, _, ok := symbol.GetStandardModule(modName); ok {
				if symObj, exists := symbols[ident.Value]; exists {
					sym = symObj
				}
			}
		}
	}

	var label string
	var paramsList []string

	if fnSym, ok := sym.(*symbol.FunctionSymbol); ok {
		label = fnSym.Signature(a.FunctionOf(callExpr.Function))
		for i, paramType := range fnSym.ParamTypes() {
			paramName := "arg"
			if fnLit, ok := callExpr.Function.(*ast.FunctionLiteral); ok && i < len(fnLit.Parameters) {
				paramName = fnLit.Parameters[i].Name
			}
			paramsList = append(paramsList, fmt.Sprintf("%s: %s", paramName, paramType.String()))
		}
	} else if builtinSym, ok := sym.(*symbol.BuiltinSymbol); ok {
		label = builtinSym.Label
		paramsList = builtinSym.Params
	} else {
		return nil, nil
	}

	var sigParams []lsp.ParameterInformation
	for _, p := range paramsList {
		sigParams = append(sigParams, lsp.ParameterInformation{Label: p})
	}

	sigInfo := lsp.SignatureInformation{
		Label:      label,
		Parameters: sigParams,
	}

	activeParam := 0
	targetLine := params.Position.Line + 1
	targetCol := params.Position.Character + 1

	lexerInst := lexer.New(text)
	parenDepth := 0
	bracketDepth := 0
	braceDepth := 0
	targetDepth := -1

	for {
		tok := lexerInst.NextToken()
		if tok.Type == lexer.EOF {
			break
		}

		if tok.Line > targetLine || (tok.Line == targetLine && tok.Column >= targetCol) {
			break
		}

		switch tok.Type {
		case lexer.LPAREN:
			parenDepth++
			if tok.Line == callExpr.Token.Line && tok.Column == callExpr.Token.Column {
				targetDepth = parenDepth
			}
		case lexer.RPAREN:
			parenDepth--
		case lexer.LBRACKET:
			bracketDepth++
		case lexer.RBRACKET:
			bracketDepth--
		case lexer.LBRACE:
			braceDepth++
		case lexer.RBRACE:
			braceDepth--
		case lexer.COMMA:
			if targetDepth != -1 && parenDepth == targetDepth && bracketDepth == 0 && braceDepth == 0 {
				activeParam++
			}
		}
	}

	return &lsp.SignatureHelp{
		Signatures:      []lsp.SignatureInformation{sigInfo},
		ActiveSignature: intPtr(0),
		ActiveParameter: &activeParam,
	}, nil
}

func intPtr(i int) *int {
	return &i
}
