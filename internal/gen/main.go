// Command gen writes operations_gen.go from openapi.json: the operation table, one input struct
// per operation and one method per operation.
//
//	go run ./internal/gen            rewrite
//	go run ./internal/gen -check     exit 1 when the file is stale
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"go/format"
	"os"
	"regexp"
	"sort"
	"strings"
)

type obj = map[string]any

func main() {
	check := flag.Bool("check", false, "fail when operations_gen.go is stale")
	spec := flag.String("spec", "openapi.json", "OpenAPI file")
	out := flag.String("out", "operations_gen.go", "output file")
	flag.Parse()
	raw, err := os.ReadFile(*spec)
	must(err)
	var doc obj
	must(json.Unmarshal(raw, &doc))
	src, err := generate(doc)
	must(err)
	if *check {
		cur, _ := os.ReadFile(*out)
		if !bytes.Equal(cur, src) {
			fmt.Fprintln(os.Stderr, *out+" is stale: run go generate ./...")
			os.Exit(1)
		}
		return
	}
	must(os.WriteFile(*out, src, 0o644))
}

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func str(m obj, k string) string { s, _ := m[k].(string); return s }
func list(m obj, k string) []any { l, _ := m[k].([]any); return l }
func sub(m obj, k string) obj    { s, _ := m[k].(obj); return s }

var words = regexp.MustCompile(`[A-Za-z0-9]+`)
var initialisms = regexp.MustCompile(`(Id|Ids|Url|Urls|Api|Uri)([A-Z]|$)`)

// ident turns "channelIds" or "inviteLink.create" into an exported Go name.
func ident(s string) string {
	var b strings.Builder
	for _, w := range words.FindAllString(s, -1) {
		b.WriteString(strings.ToUpper(w[:1]) + w[1:])
	}
	r := b.String()
	for i := 0; i < 2; i++ { // twice: matches overlap ("IdUrl")
		r = initialisms.ReplaceAllStringFunc(r, func(m string) string {
			g := initialisms.FindStringSubmatch(m)
			if base, plural := strings.CutSuffix(g[1], "s"); plural {
				return strings.ToUpper(base) + "s" + g[2] // Ids -> IDs, Urls -> URLs
			}
			return strings.ToUpper(g[1]) + g[2]
		})
	}
	if r == "" || (r[0] >= '0' && r[0] <= '9') {
		r = "X" + r
	}
	return r
}

type typ struct {
	expr    string
	scalar  bool // a pointer when optional, so false and 0 can be sent
	comment string
}

func goType(s obj) typ {
	if s == nil {
		return typ{expr: "any"}
	}
	if e := list(s, "enum"); len(e) > 0 {
		var vals []string
		for _, v := range e {
			vals = append(vals, fmt.Sprint(v))
		}
		return typ{"string", true, "one of: " + strings.Join(vals, ", ")}
	}
	if opts := list(s, "anyOf"); opts != nil {
		var real []obj
		nullable := false
		for _, o := range opts {
			m := o.(obj)
			if _, not := m["not"]; not || str(m, "type") == "null" {
				nullable = true
			} else {
				real = append(real, m)
			}
		}
		if len(real) == 1 && nullable {
			t := goType(real[0])
			if !strings.HasPrefix(t.expr, "*") && t.scalar {
				t.expr = "*" + t.expr
				t.scalar = false
			}
			return t
		}
		return typ{expr: "any"}
	}
	switch str(s, "type") {
	case "string":
		return typ{"string", true, ""}
	case "integer":
		return typ{"int", true, ""}
	case "number":
		return typ{"float64", true, ""}
	case "boolean":
		return typ{"bool", true, ""}
	case "array":
		return typ{"[]" + goType(sub(s, "items")).expr, false, ""}
	case "object":
		return typ{"map[string]any", false, ""}
	}
	return typ{expr: "any"}
}

type field struct{ name, jsonName, expr, comment string }

func generate(doc obj) ([]byte, error) {
	type op struct {
		id, verb, path, summary string
		node                    obj
	}
	var ops []op
	for path, item := range sub(doc, "paths") {
		for verb, o := range item.(obj) {
			n := o.(obj)
			ops = append(ops, op{str(n, "operationId"), strings.ToUpper(verb), path, str(n, "summary"), n})
		}
	}
	sort.Slice(ops, func(i, j int) bool { return ops[i].id < ops[j].id })

	var table, inputs, methods bytes.Buffer
	seen := map[string]string{}
	for _, o := range ops {
		name := ident(o.id)
		if prev, dup := seen[name]; dup {
			return nil, fmt.Errorf("%s and %s share the Go name %s", prev, o.id, name)
		}
		seen[name] = o.id

		var query []string
		fields := []field{}
		used := map[string]bool{}
		add := func(jsonName string, s obj, required bool) {
			t := goType(s)
			expr, tag := t.expr, jsonName
			if !required {
				if t.scalar {
					expr = "*" + expr
				}
				tag += ",omitempty"
			}
			n := ident(jsonName)
			for used[n] {
				n += "_"
			}
			used[n] = true
			for i, f := range fields { // a field named by both the path and the body keeps one entry
				if f.jsonName == jsonName {
					fields = append(fields[:i], fields[i+1:]...)
					break
				}
			}
			fields = append(fields, field{n, tag, expr, t.comment})
		}
		for _, p := range list(o.node, "parameters") {
			pm := p.(obj)
			if str(pm, "in") == "query" {
				query = append(query, str(pm, "name"))
			}
			req, _ := pm["required"].(bool)
			add(str(pm, "name"), sub(pm, "schema"), req)
		}
		body := sub(sub(sub(sub(o.node, "requestBody"), "content"), "application/json"), "schema")
		props := sub(body, "properties")
		var keys []string
		for k := range props {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		requiredBody := map[string]bool{}
		for _, r := range list(body, "required") {
			requiredBody[r.(string)] = true
		}
		for _, k := range keys {
			add(k, props[k].(obj), requiredBody[k])
		}
		loose := len(fields) == 0 && body != nil
		anyRequired := false
		for _, f := range fields {
			if !strings.Contains(f.jsonName, ",omitempty") {
				anyRequired = true
			}
		}

		q, _ := json.Marshal(query)
		if query == nil {
			q = []byte("nil")
		} else {
			q = []byte("[]string" + strings.NewReplacer("[", "{", "]", "}").Replace(string(q)))
		}
		fmt.Fprintf(&table, "\t%q: {%q, %q, %s},\n", o.id, o.verb, o.path, q)

		in, arg, send := "", "", "nil"
		switch {
		case loose:
			arg, send = ", in map[string]any", "in"
		case len(fields) > 0:
			typeName := name + "Input"
			fmt.Fprintf(&inputs, "// %s is the input of %s: path, query and body fields in one struct.\ntype %s struct {\n", typeName, o.id, typeName)
			for _, f := range fields {
				c := ""
				if f.comment != "" {
					c = " // " + f.comment
				}
				fmt.Fprintf(&inputs, "\t%s %s `json:%q`%s\n", f.name, f.expr, f.jsonName, c)
			}
			inputs.WriteString("}\n\n")
			in = typeName
			if anyRequired {
				arg = ", in " + in
			} else {
				arg = ", in *" + in
			}
			send = "in"
		}
		summary := o.summary
		if summary == "" {
			summary = o.id
		}
		fmt.Fprintf(&methods, "// %s: %s.\nfunc (c *Client) %s(ctx context.Context%s, opts ...CallOption) (any, error) {\n\tvar out any\n\terr := c.Call(ctx, %q, %s, &out, opts...)\n\treturn out, err\n}\n\n",
			name, strings.TrimRight(summary, "."), name, arg, o.id, send)
	}
	var b bytes.Buffer
	b.WriteString("// Code generated by internal/gen from openapi.json. DO NOT EDIT.\n\npackage indrava\n\nimport \"context\"\n\n")
	b.WriteString("var operations = map[string]operation{\n" + table.String() + "}\n\n")
	b.Write(inputs.Bytes())
	b.Write(methods.Bytes())
	b.Write(webhookTypes(doc))
	return format.Source(b.Bytes())
}

// webhookTypes writes the event type constants, one struct per event's data and the table Event.Decode uses.
func webhookTypes(doc obj) []byte {
	schemas := sub(sub(doc, "components"), "schemas")
	var events []string
	for k := range sub(doc, "webhooks") {
		events = append(events, k)
	}
	sort.Strings(events)
	var consts, table, structs bytes.Buffer
	var dataStruct func(name, comment string, s obj)
	var dataType func(name string, s obj) string
	dataType = func(name string, s obj) string {
		t, _ := s["type"].(string)
		nullable := false
		if l, ok := s["type"].([]any); ok { // [x, "null"]
			for _, v := range l {
				if v != "null" {
					t = v.(string)
				} else {
					nullable = true
				}
			}
		}
		var e string
		switch t {
		case "string":
			e = "string"
		case "integer":
			e = "int"
		case "number":
			e = "float64"
		case "boolean":
			e = "bool"
		case "array":
			return "[]" + dataType(name+"Item", sub(s, "items"))
		case "object":
			if len(sub(s, "properties")) == 0 {
				return "map[string]any"
			}
			dataStruct(name, "", s)
			e = name
		default:
			return "any"
		}
		if nullable {
			return "*" + e
		}
		return e
	}
	dataStruct = func(name, comment string, s obj) {
		props := sub(s, "properties")
		var keys []string
		for k := range props {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		required := map[string]bool{}
		for _, r := range list(s, "required") {
			required[r.(string)] = true
		}
		var body bytes.Buffer
		for _, k := range keys {
			f := ident(k)
			t, tag := dataType(name+f, props[k].(obj)), k
			if !required[k] {
				if !strings.HasPrefix(t, "*") && !strings.HasPrefix(t, "[]") && !strings.HasPrefix(t, "map") && t != "any" {
					t = "*" + t
				}
				tag += ",omitempty"
			}
			fmt.Fprintf(&body, "\t%s %s `json:%q`\n", f, t, tag)
		}
		fmt.Fprintf(&structs, "%stype %s struct {\n%s}\n\n", comment, name, body.String())
	}
	for _, ev := range events {
		ref := str(sub(sub(sub(sub(sub(sub(sub(doc, "webhooks"), ev), "post"), "requestBody"), "content"), "application/json"), "schema"), "$ref")
		p := strings.TrimSuffix(strings.TrimPrefix(ref, "#/components/schemas/"), "Event")
		fmt.Fprintf(&consts, "\tEvent%s EventType = %q\n", p, ev)
		fmt.Fprintf(&table, "\tEvent%s: func() any { return new(%sData) },\n", p, p)
		dataStruct(p+"Data", "// "+p+"Data is the data of "+ev+": "+strings.TrimRight(str(sub(schemas, p+"Event"), "description"), ".")+".\n", sub(schemas, p+"Data"))
	}
	var b bytes.Buffer
	b.WriteString("// EventType is the type of a webhook event.\ntype EventType string\n\n// Every webhook event type.\nconst (\n" + consts.String() + ")\n\n")
	b.WriteString("var eventData = map[EventType]func() any{\n" + table.String() + "}\n\n")
	b.Write(structs.Bytes())
	return b.Bytes()
}
