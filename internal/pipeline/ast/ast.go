package ast

import (
	"caja-cli/internal/pipeline/lexer"
	"slices"
	"strings"
)

// Node is the base interface for every element in the abstract syntax tree.
// Every node can report the literal text of its originating token and produce
// a human-readable string representation of itself.
type Node interface {
	TokenLiteral() string
	String() string
}

// Statement represents an AST node that performs an action (e.g. an
// assignment). It embeds Node and adds the unexported statementNode marker
// method to distinguish statements from expressions at compile time.
type Statement interface {
	Node
	statementNode()
}

// Expression represents an AST node that produces a value (e.g. a number
// literal or an infix operation). It embeds Node and adds the unexported
// expressionNode marker method to distinguish expressions from statements.
type Expression interface {
	Node
	expressionNode()
}

// Program is the root node of every parsed AST. It holds the ordered list of
// top-level statements that make up the source program.
type Program struct {
	Statements []Statement
}

func (p *Program) TokenLiteral() string {
	if len(p.Statements) > 0 {
		return p.Statements[0].TokenLiteral()
	}

	return ""
}

func (p *Program) String() string {
	output := ""
	for _, statement := range p.Statements {
		output += statement.String()
	}
	return output
}

// NilLiteral is an expression node that represents a nil constant.
// Token carries the original tokenizer.Token.
type NilLiteral struct {
	Token lexer.Token
}

func (n *NilLiteral) expressionNode()      {}
func (n *NilLiteral) TokenLiteral() string { return n.Token.Literal }
func (n *NilLiteral) String() string       { return n.Token.Literal }

// NumberLiteral is an expression node that represents a numeric constant.
// Token carries the original tokenizer.Token, and Value holds the parsed
// float64 representation of the literal.
type NumberLiteral struct {
	Token lexer.Token
	Value float64
}

func (n *NumberLiteral) expressionNode() {}
func (n *NumberLiteral) TokenLiteral() string {
	return n.Token.Literal
}
func (n *NumberLiteral) String() string { return n.Token.Literal }

// StringLiteral is an expression node that represents a string constant.
// Token carries the original tokenizer.Token, and Value holds the string content.
type StringLiteral struct {
	Token lexer.Token
	Value string
}

func (sl *StringLiteral) expressionNode()      {}
func (sl *StringLiteral) TokenLiteral() string { return sl.Token.Literal }
func (sl *StringLiteral) String() string       { return `"` + sl.Value + `"` }

// InterpolatedStringSegment is one piece of an interpolated string literal:
// either a literal text chunk (Expr == nil) or an embedded expression
// (Text == ""), e.g. `"${req.method} ${req.path}"` is the segment sequence
// [{Expr: req.method}, {Text: " "}, {Expr: req.path}].
type InterpolatedStringSegment struct {
	Text string
	Expr Expression
}

// InterpolatedStringLiteral is an expression node for a Kotlin-style
// interpolated string ("...${expr}..."). It sits alongside StringLiteral
// rather than replacing it — a string literal with no "${" in it still
// parses as a plain StringLiteral, unchanged.
type InterpolatedStringLiteral struct {
	Token    lexer.Token
	Segments []InterpolatedStringSegment
}

func (isl *InterpolatedStringLiteral) expressionNode()      {}
func (isl *InterpolatedStringLiteral) TokenLiteral() string { return isl.Token.Literal }
func (isl *InterpolatedStringLiteral) String() string {
	out := `"`
	for _, seg := range isl.Segments {
		if seg.Expr != nil {
			out += "${" + seg.Expr.String() + "}"
		} else {
			out += seg.Text
		}
	}
	return out + `"`
}

// BooleanLiteral is an expression node that represents a boolean constant.
// Token carries the original tokenizer.Token, and Value holds the boolean value.
type BooleanLiteral struct {
	Token lexer.Token
	Value bool
}

func (b *BooleanLiteral) expressionNode()      {}
func (b *BooleanLiteral) TokenLiteral() string { return b.Token.Literal }
func (b *BooleanLiteral) String() string       { return b.Token.Literal }

// DateLiteral is an expression node that represents a date constant.
// Token carries the original tokenizer.Token, and Value holds the date content.
type DateLiteral struct {
	Token lexer.Token
	Value string
}

func (dl *DateLiteral) expressionNode()      {}
func (dl *DateLiteral) TokenLiteral() string { return dl.Token.Literal }
func (dl *DateLiteral) String() string       { return "'" + dl.Value + "'" }

// ArrayLiteral is an expression node that represents a list of values.
// Token carries the original tokenizer.Token (typically '['), and Elements
// holds the ordered slice of expressions that make up the array's contents.
type ArrayLiteral struct {
	Token    lexer.Token
	RBracket lexer.Token // the closing bracket, so the literal's span covers it
	Elements []Expression
}

func (al *ArrayLiteral) expressionNode()      {}
func (al *ArrayLiteral) TokenLiteral() string { return al.Token.Literal }
func (al *ArrayLiteral) String() string {
	out := "["
	for i, el := range al.Elements {
		out += el.String()
		if i != len(al.Elements)-1 {
			out += ", "
		}
	}
	out += "]"
	return out
}

// Parameter represents a single parameter in a function declaration, containing
// its Name and expected Type.
type Parameter struct {
	Token lexer.Token // The token for the parameter name
	Name  string
	Type  *TypeExpr
	// Default is the value of an argument that a call leaves out, or nil.
	Default      Expression
	DefaultToken lexer.Token // The first token of Default

	// computed declares the function that computes Default from the parameters
	// before this one. For the parameter b of
	// "let f = fn(a: Number, b: Number = a + 1) ...", that is
	// "const f.b = fn(a: Number) -> Number { return a + 1 }". No name in the
	// source has a dot. The name is empty if the function has none itself.
	computed *ConstStatement
}

// HasDefault tells whether a call can leave out the parameter at an index. A
// nil function has no parameters.
func (fl *FunctionLiteral) HasDefault(index int) bool {
	return fl != nil && index < len(fl.Parameters) && fl.Parameters[index].Default != nil
}

// DefaultFunction returns the function that computes the default value.
func (p *Parameter) DefaultFunction() *FunctionLiteral { return p.computed.Value.(*FunctionLiteral) }

// PrepareDefaults makes the functions for the default values, when all
// parameters are known.
func (fl *FunctionLiteral) PrepareDefaults() {
	var before []*Parameter
	for _, p := range fl.Parameters {
		if p.Default != nil {
			p.computed = &ConstStatement{
				Token: p.DefaultToken,
				Name:  &Identifier{Token: p.Token},
				Value: &FunctionLiteral{
					Token:          fl.Token,
					TypeParameters: fl.TypeParameters,
					Parameters:     slices.Clone(before),
					ReturnType:     p.Type,
					DefaultOf:      p.Name,
					Body: &BlockStatement{
						Token:      p.DefaultToken,
						Statements: []Statement{&ReturnStatement{Token: p.DefaultToken, ReturnValue: p.Default}},
					},
				},
			}
		}
		before = append(before, &Parameter{Token: p.Token, Name: p.Name, Type: p.Type})
	}
}

// NameDefaults names the functions for the default values of a function that a
// variable is declared with.
func NameDefaults(name *Identifier, value Expression) {
	literal, ok := value.(*FunctionLiteral)
	if !ok {
		return
	}
	for _, p := range literal.Parameters {
		if p.computed != nil {
			p.computed.Name.Value = DefaultName(name.Value, p.Name)
		}
	}
}

// Defaults returns the declarations of the functions for the default values of
// a function, which have to come before its own. It returns nil for any other
// value, and for a function without a name.
func Defaults(value Expression) []*ConstStatement {
	literal, ok := value.(*FunctionLiteral)
	if !ok {
		return nil
	}
	var defaults []*ConstStatement
	for _, p := range literal.Parameters {
		if p.computed != nil && p.computed.Name.Value != "" {
			defaults = append(defaults, p.computed)
		}
	}
	return defaults
}

// DefaultName is the name of the function that computes a default value.
func DefaultName(function, parameter string) string { return function + "." + parameter }

// ShapeExpression is ::Name or ::module.Name, the shape of a type or function.
type ShapeExpression struct {
	Token  lexer.Token // The '::' token
	Module *Identifier // nil without one
	Name   *Identifier
	// TypeArguments are those in ::Box::<Number>.
	TypeArguments []string
}

func (s *ShapeExpression) expressionNode()      {}
func (s *ShapeExpression) TokenLiteral() string { return s.Token.Literal }
func (s *ShapeExpression) String() string {
	text := "::"
	if s.Module != nil {
		text += s.Module.Value + "."
	}
	text += s.Name.Value
	if len(s.TypeArguments) > 0 {
		text += "::<" + strings.Join(s.TypeArguments, ", ") + ">"
	}
	return text
}

// Annotation is @name(arguments) above a declaration or a field: a call whose
// result belongs to that item. It never changes what the item does.
type Annotation struct {
	Token lexer.Token // The '@' token
	Call  *CallExpression
}

func (a *Annotation) TokenLiteral() string { return a.Token.Literal }
func (a *Annotation) String() string       { return "@" + a.Call.String() }

// Annotated is embedded in everything that can have annotations.
type Annotated struct {
	Annotations []*Annotation
}

// Annotate sets the annotations, in the order of the source.
func (a *Annotated) Annotate(annotations []*Annotation) { a.Annotations = annotations }

func (a *Annotated) annotations() []*Annotation { return a.Annotations }

// DefaultArgument stands for an argument that a call leaves out. The analyzer
// makes it, so it is never a part of the tree.
type DefaultArgument struct {
	// Function is what the call has before the arguments.
	Function  Expression
	Parameter string
}

func (d *DefaultArgument) expressionNode()      {}
func (d *DefaultArgument) TokenLiteral() string { return "" }
func (d *DefaultArgument) String() string       { return d.Parameter }

func (p *Parameter) TokenLiteral() string { return p.Token.Literal }

func (p *Parameter) String() string {
	text := p.Name + ": " + p.Type.Text()
	if p.Default != nil {
		text += " = " + p.Default.String()
	}
	return text
}

// FunctionLiteral is an expression node that represents a function definition.
// It includes the parameters, optional return type, and the function body.
type FunctionLiteral struct {
	Token          lexer.Token
	TypeParameters []string
	Parameters     []*Parameter
	ReturnType     *TypeExpr
	Body           *BlockStatement
	IsMemo         bool
	// DefaultOf is the parameter whose default value this computes, if any.
	DefaultOf string
}

func (fl *FunctionLiteral) expressionNode()      {}
func (fl *FunctionLiteral) TokenLiteral() string { return fl.Token.Literal }
func (fl *FunctionLiteral) String() string {
	out := ""
	if fl.IsMemo {
		out += "memo "
	}
	out += fl.Token.Literal

	if len(fl.TypeParameters) > 0 {
		out += "<" + strings.Join(fl.TypeParameters, ", ") + ">"
	}

	out += "("

	if len(fl.Parameters) > 0 {
		for i, param := range fl.Parameters {
			out += param.String()
			if i != len(fl.Parameters)-1 {
				out += ", "
			}
		}
	}

	out += ")"
	if fl.ReturnType.Text() != "" {
		out += " -> " + fl.ReturnType.Text()
	}
	out += " { ... }"
	return out
}

// StructLiteral is an expression node representing a struct instantiation.
// It holds the struct name identifier and a map of provided field values.
type StructLiteral struct {
	Token         lexer.Token
	RBrace        lexer.Token // the closing brace, so the literal's span covers it
	StructName    string
	NameRef       *TypeRef // positioned form of StructName, for go-to-definition
	TypeArguments []string
	Fields        map[string]Expression
}

func (sl *StructLiteral) expressionNode()      {}
func (sl *StructLiteral) TokenLiteral() string { return sl.Token.Literal }
func (sl *StructLiteral) String() string {
	var out string
	structName := sl.StructName
	if len(sl.TypeArguments) > 0 {
		structName += "::<" + strings.Join(sl.TypeArguments, ", ") + ">"
	}
	out += structName + " {"
	var fields []string
	for name, val := range sl.Fields {
		fields = append(fields, name+": "+val.String())
	}
	out += strings.Join(fields, ", ")
	out += "}"
	return out
}

// LetStatement is a statement node that represents a variable declaration
// and initialization (e.g. "let rate = 100"). Token holds the "let" keyword token,
// Name is the target identifier, and Value is the right-hand-side expression.
type LetStatement struct {
	Annotated
	Token     lexer.Token
	Name      *Identifier
	Value     Expression
	IsPrivate bool
	IsActive  bool
	ValueType *TypeExpr
}

func (ls *LetStatement) statementNode()       {}
func (ls *LetStatement) TokenLiteral() string { return ls.Token.Literal }
func (ls *LetStatement) String() string {
	var out string
	if ls.IsPrivate {
		out += "private "
	}
	out += ls.TokenLiteral() + " "
	if ls.IsActive {
		out += "active "
	}
	out += ls.Name.String()

	if ls.ValueType.Text() != "" {
		out += ": " + ls.ValueType.Text()
	}

	out += " = "

	if ls.Value != nil {
		out += ls.Value.String()
	}
	return out
}

// ConstStatement is a statement node that represents an immutable variable declaration
// and initialization (e.g. "const rate = 100"). Token holds the "const" keyword token,
// Name is the target identifier, and Value is the right-hand-side expression.
type ConstStatement struct {
	Annotated
	Token     lexer.Token
	Name      *Identifier
	Value     Expression
	IsPrivate bool
	ValueType *TypeExpr
}

func (cs *ConstStatement) statementNode()       {}
func (cs *ConstStatement) TokenLiteral() string { return cs.Token.Literal }
func (cs *ConstStatement) String() string {
	var out string
	if cs.IsPrivate {
		out += "private "
	}
	out += cs.TokenLiteral() + " " + cs.Name.String()

	if cs.ValueType.Text() != "" {
		out += ": " + cs.ValueType.Text()
	}

	out += " = "

	if cs.Value != nil {
		out += cs.Value.String()
	}
	return out
}

// ImportStatement represents an import declaration (e.g. "import second").
// Token holds the "import" keyword token, and Name is the module identifier.
type ImportStatement struct {
	Token lexer.Token
	Name  *Identifier
	Path  string
	// HasAlias tells whether "as" gave the Name. Otherwise it's the last part
	// of the Path.
	HasAlias     bool
	NamedImports []*Identifier
	// IsWildcard marks `import * from mod`, which binds every exported member
	// of the module directly into the importing scope. Mutually exclusive with
	// NamedImports by construction (the parser treats '*' and '{' as
	// alternatives), and carries no per-name nodes of its own — the members are
	// resolved from the module's symbol table during analysis.
	IsWildcard bool
}

func (is *ImportStatement) statementNode()       {}
func (is *ImportStatement) TokenLiteral() string { return is.Token.Literal }
func (is *ImportStatement) String() string {
	var out string
	out += is.TokenLiteral()

	if is.IsWildcard {
		out += " * from"
	}

	if len(is.NamedImports) > 0 {
		out += " { "
		for i, name := range is.NamedImports {
			out += name.String()
			if i < len(is.NamedImports)-1 {
				out += ", "
			}
		}
		out += " } from"
	}

	if is.Path != "" && is.Path != is.Name.Value {
		// If path is a string literal and basename is not the bound name, we might have an alias or just standard string behavior.
		basename := is.Path
		for i := len(basename) - 1; i >= 0; i-- {
			if basename[i] == '/' {
				basename = basename[i+1:]
				break
			}
		}
		if is.Name.Value != basename {
			out += " \"" + is.Path + "\" as " + is.Name.Value
			return out
		}
		out += " \"" + is.Path + "\""
		return out
	}
	if is.Path != is.Name.Value {
		// Ident alias: import mod as alias
		out += " " + is.Path + " as " + is.Name.Value
		return out
	}
	out += " " + is.Path
	return out
}

// ReturnStatement is a statement node that represents an explicit return from
// the script (e.g. "return rate * 2"). Token holds the "return" keyword token
// and ReturnValue is the expression whose result becomes the script's output.
type ReturnStatement struct {
	Token       lexer.Token
	ReturnValue Expression
}

func (r *ReturnStatement) statementNode()       {}
func (r *ReturnStatement) TokenLiteral() string { return r.Token.Literal }
func (r *ReturnStatement) String() string {
	if r.ReturnValue != nil {
		return r.TokenLiteral() + " " + r.ReturnValue.String()
	}
	return r.TokenLiteral()
}

// AssignStatement is a statement node that binds the result of an expression
// to an identifier (e.g. "rate = 100 / 2"). Token holds the '=' token, Name
// is the target identifier, and Value is the right-hand-side expression.
type AssignStatement struct {
	Token lexer.Token
	Name  *Identifier
	Value Expression
}

func (a *AssignStatement) statementNode() {}
func (a *AssignStatement) TokenLiteral() string {
	return a.Token.Literal
}
func (a *AssignStatement) String() string {
	return a.Name.String() + " = " + a.Value.String()
}

// BlockStatement is a statement node that represents a sequence of statements
// grouped together, typically enclosed in curly braces. Token holds the '{' token,
// and Statements contains the ordered list of statements within the block.
type BlockStatement struct {
	Token      lexer.Token
	RBrace     lexer.Token // the closing brace, so the body's span covers it
	Statements []Statement
}

func (bs *BlockStatement) statementNode()       {}
func (bs *BlockStatement) TokenLiteral() string { return bs.Token.Literal }
func (bs *BlockStatement) String() string {
	var out string
	for _, s := range bs.Statements {
		out += s.String()
	}
	return out
}

// FunctionSignature represents the expected type signature of a function,
// including its parameter types and optional return type.
type FunctionSignature struct {
	ParamTypes []*TypeExpr
	ReturnType *TypeExpr
}

func (fs *FunctionSignature) String() string {
	out := "fn("

	if len(fs.ParamTypes) > 0 {
		for i, param := range fs.ParamTypes {
			out += param.Text()
			if i != len(fs.ParamTypes)-1 {
				out += ", "
			}
		}
	}

	out += ")"
	if fs.ReturnType.Text() != "" {
		out += " -> " + fs.ReturnType.Text()
	}

	return out
}

// StructField represents a single field definition within a struct type alias,
// holding the field's name, expected type string, and constant modifier.
type StructField struct {
	Annotated
	Name       *Identifier
	Type       *TypeExpr
	IsConstant bool
}

func (sf *StructField) String() string {
	if sf.IsConstant {
		return "const " + sf.Name.String() + " " + sf.Type.Text()
	}
	return sf.Name.String() + " " + sf.Type.Text()
}

// StructDefinition represents the body of a struct type declaration,
// containing the struct keyword token and a slice of field definitions.
type StructDefinition struct {
	Token  lexer.Token // The 'struct' token
	RBrace lexer.Token // the closing brace, so the body's span covers it
	Fields []StructField
}

func (sd *StructDefinition) String() string {
	var out string
	out += "struct {\n"
	for _, f := range sd.Fields {
		out += "  " + f.String() + "\n"
	}
	out += "}"
	return out
}

// TypeConstraintStatement represents a predicate subtyping definition.
// e.g., define MajorCustomer from Customer with: fn(c: Customer) -> Boolean { ... }
type TypeConstraintStatement struct {
	Annotated
	Token     lexer.Token // The 'define' token
	Name      *Identifier // The new constrained type name
	BaseType  *Identifier // The base type being constrained
	Predicate Expression  // The constraint expression (usually a function literal)
}

func (ts *TypeConstraintStatement) statementNode()       {}
func (ts *TypeConstraintStatement) TokenLiteral() string { return ts.Token.Literal }
func (ts *TypeConstraintStatement) String() string {
	out := ts.TokenLiteral() + " " + ts.Name.String() + " constraints " + ts.BaseType.String() + " with: "
	if ts.Predicate != nil {
		out += ts.Predicate.String()
	}
	return out
}

// TypeAliasStatement represents a top-level type alias declaration
// (e.g. "type BinaryOp fn(Number, Number): Number"). It holds the "type" token,
// Name is the new alias identifier, and Signature is the function signature.
// UnionStatement declares a closed union type as a named set of existing
// struct type variants, e.g. `union Animal = Cat | Dog | Pig`.
type UnionStatement struct {
	Annotated
	Token     lexer.Token // The 'union' token
	Name      *Identifier
	Variants  []*Identifier
	IsPrivate bool
}

func (us *UnionStatement) statementNode()       {}
func (us *UnionStatement) TokenLiteral() string { return us.Token.Literal }
func (us *UnionStatement) String() string {
	var names []string
	for _, v := range us.Variants {
		names = append(names, v.Value)
	}

	out := ""
	if us.IsPrivate {
		out += "private "
	}
	out += us.TokenLiteral() + " " + us.Name.String() + " = " + strings.Join(names, " | ")
	return out
}

// EnumMember represents one `Name = literal` entry inside an enum
// declaration. Value is restricted by the parser to a literal expression
// (currently only *StringLiteral) — the analyzer is what actually enforces
// that restriction and infers the enum's backing type from it.
type EnumMember struct {
	Name  *Identifier
	Value Expression
}

func (em *EnumMember) String() string {
	return em.Name.String() + " = " + em.Value.String()
}

// EnumStatement declares a closed enum type whose backing primitive type is
// inferred from its members' literal values, e.g.
// `enum CSSProperty { Padding = "padding", Margin = "margin" }`. Unlike
// UnionStatement (a closed set of struct-type variants), an enum value
// widens implicitly to its backing type but a bare value of the backing
// type does not narrow to the enum — see analyzer.go's analyzeEnumStatement
// and symbol.EnumSymbol for the asymmetric Equals rule that enforces this.
type EnumStatement struct {
	Annotated
	Token     lexer.Token // The 'enum' token
	Name      *Identifier
	Members   []EnumMember
	IsPrivate bool
}

func (es *EnumStatement) statementNode()       {}
func (es *EnumStatement) TokenLiteral() string { return es.Token.Literal }
func (es *EnumStatement) String() string {
	var members []string
	for _, m := range es.Members {
		members = append(members, m.String())
	}

	out := ""
	if es.IsPrivate {
		out += "private "
	}
	out += es.TokenLiteral() + " " + es.Name.String() + " { " + strings.Join(members, ", ") + " }"
	return out
}

type TypeAliasStatement struct {
	Annotated
	Token            lexer.Token
	Name             *Identifier
	TypeParameters   []string           // Used for generic aliases like type Map<K, V> ...
	Signature        *FunctionSignature // Used for fn(...) types
	TargetType       *TypeExpr          // Used for simple alias types like Number, [String], etc.
	StructDefinition *StructDefinition  // Used for struct types
	IsPrivate        bool
}

func (ts *TypeAliasStatement) statementNode()       {}
func (ts *TypeAliasStatement) TokenLiteral() string { return ts.Token.Literal }
func (ts *TypeAliasStatement) String() string {
	var out string
	if ts.IsPrivate {
		out += "private "
	}

	namePart := ts.Name.String()
	if len(ts.TypeParameters) > 0 {
		namePart += "<" + strings.Join(ts.TypeParameters, ", ") + ">"
	}

	if ts.Signature != nil {
		out += ts.TokenLiteral() + " " + namePart + " " + ts.Signature.String()
	} else if ts.StructDefinition != nil {
		out += ts.TokenLiteral() + " " + namePart + " " + ts.StructDefinition.String()
	} else {
		out += ts.TokenLiteral() + " " + namePart + " " + ts.TargetType.Text()
	}

	return out
}

// ExpressionStatement wraps a standalone expression that appears as a
// top-level statement (e.g. "rate + 50"). Token is the first token of the
// expression, and Expression holds the parsed expression tree.
type ExpressionStatement struct {
	Token      lexer.Token
	Expression Expression
}

func (e *ExpressionStatement) statementNode() {}
func (e *ExpressionStatement) TokenLiteral() string {
	return e.Token.Literal
}
func (e *ExpressionStatement) String() string {
	return e.Expression.String()
}

// Identifier is an expression node that represents a named variable reference.
// Token carries the original tokenizer.Token and Value holds the identifier's
// name as a plain string.
type Identifier struct {
	Token lexer.Token // The lexer.IDENT token
	Value string
}

func (i *Identifier) expressionNode()      {}
func (i *Identifier) TokenLiteral() string { return i.Token.Literal }
func (i *Identifier) String() string       { return i.Value }

// GenericIdentifier represents an identifier with generic type arguments,
// e.g. CustomStruct::<String>. Used temporarily during parsing to pass
// turbofish arguments to StructLiteral.
type GenericIdentifier struct {
	Token         lexer.Token // The '::' token
	Identifier    *Identifier
	TypeArguments []string
}

func (gi *GenericIdentifier) expressionNode()      {}
func (gi *GenericIdentifier) TokenLiteral() string { return gi.Token.Literal }
func (gi *GenericIdentifier) String() string {
	return gi.Identifier.Value + "::<" + strings.Join(gi.TypeArguments, ", ") + ">"
}

// PrefixExpression represents a prefix operator and its operand expression.
type PrefixExpression struct {
	Token    lexer.Token // The prefix token, e.g.: ! or -
	Operator string
	Right    Expression
}

func (p *PrefixExpression) expressionNode()      {}
func (p *PrefixExpression) TokenLiteral() string { return p.Token.Literal }
func (p *PrefixExpression) String() string {
	return "(" + p.Operator + p.Right.String() + ")"
}

// InfixExpression is an expression node for binary operations such as
// addition, subtraction, multiplication, and division. It stores the operator
// token, the operator symbol as a string, and the left and right operands.
type InfixExpression struct {
	Token    lexer.Token
	Left     Expression
	Operator string
	Right    Expression
}

func (i *InfixExpression) expressionNode() {}
func (i *InfixExpression) TokenLiteral() string {
	return i.Token.Literal
}
func (i *InfixExpression) String() string {
	return "(" + i.Left.String() + " " + i.Operator + " " + i.Right.String() + ")"
}

// IsExpression narrows a union-typed value to one of its variants, e.g.
// `animal is Cat`, evaluating to the matching variant or nil.
type IsExpression struct {
	Token    lexer.Token // The 'is' token
	Left     Expression
	TypeName *TypeRef
}

func (ie *IsExpression) expressionNode()      {}
func (ie *IsExpression) TokenLiteral() string { return ie.Token.Literal }
func (ie *IsExpression) String() string {
	return "(" + ie.Left.String() + " is " + ie.TypeName.String() + ")"
}

// IfExpression is an expression node that represents a conditional branching
// construct. Token holds the 'if' token, Condition is the expression to be
// evaluated, Consequence is the block of statements to execute if the condition
// is true, and Alternative is the optional block of statements to execute if
// the condition is false.
type IfExpression struct {
	Token       lexer.Token
	Condition   Expression
	Consequence *BlockStatement
	Alternative *BlockStatement
}

func (ie *IfExpression) expressionNode()      {}
func (ie *IfExpression) TokenLiteral() string { return ie.Token.Literal }
func (ie *IfExpression) String() string {
	out := "if " + ie.Condition.String() + " " + ie.Consequence.String()
	if ie.Alternative != nil {
		out += " else " + ie.Alternative.String()
	}
	return out
}

// NamedArgument represents a `name: value` argument in a function call,
// e.g. the `method: "GET"` in route(method: "GET").
type NamedArgument struct {
	Token lexer.Token // the argument name's IDENT token
	Name  *Identifier
	Value Expression
}

func (na *NamedArgument) TokenLiteral() string { return na.Token.Literal }
func (na *NamedArgument) String() string       { return na.Name.Value + ": " + na.Value.String() }

// CallExpression is an expression node that represents a function invocation.
// It contains the function being called and the list of argument expressions.
type CallExpression struct {
	Token          lexer.Token // The '(' token or the '::' token
	Function       Expression  // Identifier or FunctionLiteral
	TypeArguments  []string    // Generic type arguments e.g., f::<Number>()
	Arguments      []Expression
	NamedArguments []*NamedArgument
	// HasTrailingArgument marks a call whose final positional argument came
	// from trailing-block `f(x) { ... }` or trailing-lambda `f(x) n => ...`
	// sugar. Both mean "bind this to the LAST parameter", which only matters
	// once named arguments are in play: without them the trailing argument is
	// already last, but with them the remaining positional slots no longer
	// line up left-to-right and the distinction becomes load-bearing.
	HasTrailingArgument bool
	RParenToken         lexer.Token
}

func (ce *CallExpression) expressionNode()      {}
func (ce *CallExpression) TokenLiteral() string { return ce.Token.Literal }
func (ce *CallExpression) String() string {
	out := ce.Function.String()

	if len(ce.TypeArguments) > 0 {
		out += "::<"
		for i, t := range ce.TypeArguments {
			out += t
			if i != len(ce.TypeArguments)-1 {
				out += ", "
			}
		}
		out += ">"
	}

	out += "("

	parts := []string{}
	for _, arg := range ce.Arguments {
		parts = append(parts, arg.String())
	}
	for _, na := range ce.NamedArguments {
		parts = append(parts, na.String())
	}
	out += strings.Join(parts, ", ")

	out += ")"

	return out
}

// IndexExpression is an expression node that represents an array or bracket
// notation lookup. Token carries the original tokenizer.Token (typically '['),
// Left is the expression being indexed into, and Index is the expression evaluating to the index.
type IndexExpression struct {
	Token lexer.Token
	Left  Expression
	Index Expression
}

func (ie *IndexExpression) expressionNode()      {}
func (ie *IndexExpression) TokenLiteral() string { return ie.Token.Literal }
func (ie *IndexExpression) String() string {
	return "(" + ie.Left.String() + "[" + ie.Index.String() + "])"
}

// IndexAssignmentStatement binds an expression result to an array index.
type IndexAssignmentStatement struct {
	Token lexer.Token // The '=' token
	Left  Expression  // The array being indexed
	Index Expression  // The index expression
	Value Expression  // The value being assigned
}

func (i *IndexAssignmentStatement) statementNode()       {}
func (i *IndexAssignmentStatement) TokenLiteral() string { return i.Token.Literal }
func (i *IndexAssignmentStatement) String() string {
	return i.Left.String() + "[" + i.Index.String() + "] = " + i.Value.String()
}

// PropertyExpression represents a property access via dot notation (e.g. "second.myFunc").
// Token holds the "." token, Object is the expression being accessed, and Property is the identifier.
type PropertyExpression struct {
	Token    lexer.Token
	Object   Expression
	Property *Identifier
	Safe     bool
}

func (pe *PropertyExpression) expressionNode()      {}
func (pe *PropertyExpression) TokenLiteral() string { return pe.Token.Literal }
func (pe *PropertyExpression) String() string {
	if pe.Safe {
		return "(" + pe.Object.String() + "?." + pe.Property.String() + ")"
	}
	return "(" + pe.Object.String() + "." + pe.Property.String() + ")"
}

// PropertyAssignmentStatement binds an expression result to an object's property.
type PropertyAssignmentStatement struct {
	Token    lexer.Token // The '=' token
	Object   Expression  // The object being modified
	Property *Identifier // The specific property to reassign
	Value    Expression  // The value being assigned
	Safe     bool        // True if accessed with ?.
}

func (p *PropertyAssignmentStatement) statementNode()       {}
func (p *PropertyAssignmentStatement) TokenLiteral() string { return p.Token.Literal }
func (p *PropertyAssignmentStatement) String() string {
	if p.Safe {
		return p.Object.String() + "?." + p.Property.String() + " = " + p.Value.String()
	}
	return p.Object.String() + "." + p.Property.String() + " = " + p.Value.String()
}

// MapLiteral represents a dictionary/map expression.
type MapLiteral struct {
	Token  lexer.Token
	RBrace lexer.Token // the closing brace, so the literal's span covers it
	Pairs  map[Expression]Expression
}

func (ml *MapLiteral) expressionNode()      {}
func (ml *MapLiteral) TokenLiteral() string { return ml.Token.Literal }
func (ml *MapLiteral) String() string {
	var out string
	out += "{"
	var pairs []string
	for key, value := range ml.Pairs {
		pairs = append(pairs, key.String()+": "+value.String())
	}
	out += strings.Join(pairs, ", ")
	out += "}"
	return out
}

// SafePipeExpression represents a safe pipeline operation (?>).
type SafePipeExpression struct {
	Token lexer.Token // The '?>' token
	Left  Expression
	Call  *CallExpression
}

func (sp *SafePipeExpression) expressionNode()      {}
func (sp *SafePipeExpression) TokenLiteral() string { return sp.Token.Literal }
func (sp *SafePipeExpression) String() string {
	return "(" + sp.Left.String() + " ?> " + sp.Call.Function.String() + ")"
}

// StreamPipeExpression represents a streaming pipeline stage (|>> or ?>>).
// Left may itself be a *StreamPipeExpression, forming a nested chain that
// analysis/codegen flatten by walking down Left. Call is the per-item stage
// function invocation with the upstream element bound as its first argument.
//
// When Join is non-nil, this stage's upstream item instead feeds a fixed-size
// parallel join (see JoinGroupExpression): the N calls in Join.Calls are all
// invoked concurrently on the same upstream item, and Call (which must be
// non-nil once parsing completes) consumes their N results as its own first
// N positional arguments — those N leading arguments are synthesized by
// analysis/codegen, not present in Call.Arguments as written. A Join with
// Call == nil is a dangling join group that nothing consumes (e.g. it was
// the last stage in the chain), which is a semantic error: a parallel join
// group must always be followed by another stage.
type StreamPipeExpression struct {
	Token lexer.Token // The '|>>' or '?>>' token
	Left  Expression
	Join  *JoinGroupExpression
	Call  *CallExpression
	Safe  bool // true for ?>>
}

func (sp *StreamPipeExpression) expressionNode()      {}
func (sp *StreamPipeExpression) TokenLiteral() string { return sp.Token.Literal }
func (sp *StreamPipeExpression) String() string {
	op := "|>>"
	if sp.Safe {
		op = "?>>"
	}
	if sp.Join != nil {
		if sp.Call == nil {
			return "(" + sp.Left.String() + " " + op + " " + sp.Join.String() + ")"
		}
		return "(" + sp.Left.String() + " " + op + " " + sp.Join.String() + " " + op + " " + sp.Call.Function.String() + ")"
	}
	return "(" + sp.Left.String() + " " + op + " " + sp.Call.Function.String() + ")"
}

// JoinGroupExpression represents a parenthesized, fixed-size group of
// independent function calls (f1 & f2 & ... & fn) used as a single |>>/?>>
// stage's input. Each call already has the stage's upstream item prepended
// as its own first argument (the same convention a normal stage uses). All
// calls in the group are invoked concurrently per item; the group must be
// immediately followed by another stream stage that consumes the N results
// positionally — see StreamPipeExpression.Join.
type JoinGroupExpression struct {
	Token lexer.Token // The '(' token
	Calls []*CallExpression
}

func (jg *JoinGroupExpression) expressionNode()      {}
func (jg *JoinGroupExpression) TokenLiteral() string { return jg.Token.Literal }
func (jg *JoinGroupExpression) String() string {
	var parts []string
	for _, c := range jg.Calls {
		parts = append(parts, c.Function.String())
	}
	return "(" + strings.Join(parts, " & ") + ")"
}

// AsyncExpression represents `async <expr>`. The analyzer restricts it to
// appearing only as the value of a let/const statement or as a bare
// statement — never nested inside a larger expression — since Right is
// parsed at the lowest precedence to greedily capture a full trailing pipe
// chain, which would otherwise make nesting ambiguous. Right is evaluated
// eagerly (work begins immediately); the produced value is only observable
// through a later `await`.
type AsyncExpression struct {
	Token lexer.Token // The 'async' token
	Right Expression
}

func (ae *AsyncExpression) expressionNode()      {}
func (ae *AsyncExpression) TokenLiteral() string { return ae.Token.Literal }
func (ae *AsyncExpression) String() string       { return "async " + ae.Right.String() }

// UnwrapExpression represents `unwrap <expr>`, subject to the same
// positional restriction as AsyncExpression (only legal as the value of a
// let/const/return statement or as a bare statement). Right must evaluate to
// an async value; this extracts its underlying value, blocking until the
// task is done if it isn't already.
// Kept as a separate keyword from `await` on purpose: `await` is a pure
// synchronization barrier that never produces a value, while `unwrap` is the
// only construct that extracts a value out of an async handle.
type UnwrapExpression struct {
	Token lexer.Token // The 'unwrap' token
	Right Expression
}

func (uw *UnwrapExpression) expressionNode()      {}
func (uw *UnwrapExpression) TokenLiteral() string { return uw.Token.Literal }
func (uw *UnwrapExpression) String() string       { return "unwrap " + uw.Right.String() }

// AwaitStatement represents `await p1 & p2 & ... & pn` (one or more
// '&'-joined operands) as a bare statement: a synchronization barrier that
// blocks until every listed async value is done, without producing a usable
// result itself — `await` is never a value, only `unwrap` extracts one (see
// UnwrapExpression). Individual results are retrieved afterward via separate
// `unwrap <name>` expressions.
type AwaitStatement struct {
	Token     lexer.Token // The 'await' token
	Pipelines []Expression
}

func (as *AwaitStatement) statementNode()       {}
func (as *AwaitStatement) TokenLiteral() string { return as.Token.Literal }
func (as *AwaitStatement) String() string {
	var parts []string
	for _, p := range as.Pipelines {
		parts = append(parts, p.String())
	}
	return "await " + strings.Join(parts, " & ")
}
