package codexapptest

// The outcomes of a cell of the form table.
const (
	Read    = "read"         // the known form: the value is used
	Form    = "unknown form" // ErrForm: recorded, wakes nothing; after turn/start the wake stays given
	Refusal = "refusal"      // an RPCError: after turn/start the wake is owed again
	Skipped = "skipped"      // not our answer: the call ends at its deadline
)

// Kinds are the kinds of a JSON value, with the value a cell sends for
// each. In a member's row, the member's own kind sends the row's good
// value instead; "absent" leaves the member out.
var Kinds = []struct{ Name, Value string }{
	{"absent", ""}, {"null", "null"}, {"true", "true"}, {"false", "false"},
	{"number", "7"}, {"string", `"x"`}, {"array", "[]"}, {"object", "{}"},
}

// Cell is one member against one kind: the whole answer the fake sends
// for Method, in which "{{id}}" stands for the request's id and
// "{{thread}}" for the thread it names, and what the client must make of
// it.
type Cell struct {
	Member, Kind, Method, Message, Want string
}

// field is a member followed by a comma, or nothing for an absent value;
// every template has another member after it.
func field(key, v string) string {
	if v == "" {
		return ""
	}
	return `"` + key + `":` + v + `,`
}

type row struct {
	member, method string
	kind, good     string // the member's own kind, and its value in the known form
	msg            func(v string) string
	want           map[string]string // by kind; a kind not named is Form
}

const (
	refusal    = `{"id":{{id}},"error":{"code":-32603,"message":"refused"}}`
	goodTurn   = `{"id":"u1","status":"inProgress"}`
	goodThread = `{"id":"{{thread}}","status":{"type":"idle"}}`
)

var rows = []row{
	{"the message", "turn/start", "object", `{}`,
		func(v string) string { return v },
		map[string]string{"absent": Skipped, "object": Skipped}},
	{"method", "turn/start", "", "",
		func(v string) string {
			return `{"id":{{id}},` + field("method", v) + `"result":{"turn":` + goodTurn + `}}`
		},
		map[string]string{"absent": Read, "null": Skipped, "true": Skipped, "false": Skipped, "number": Skipped, "string": Skipped, "array": Skipped, "object": Skipped}},
	{"id", "turn/start", "number", `{{id}}`,
		func(v string) string { return `{` + field("id", v) + `"result":{"turn":` + goodTurn + `}}` },
		map[string]string{"number": Read, "absent": Skipped, "null": Skipped, "true": Skipped, "false": Skipped, "string": Skipped, "array": Skipped, "object": Skipped}},
	{"error", "turn/start", "object", `{"code":-32603,"message":"refused"}`,
		func(v string) string { return `{"id":{{id}},` + field("error", v) + `"z":0}` },
		map[string]string{"object": Refusal}},
	{"the error's code", "turn/start", "number", `-32603`,
		func(v string) string { return `{"id":{{id}},"error":{` + field("code", v) + `"message":"m"}}` },
		map[string]string{"number": Refusal}},
	{"result", "turn/start", "object", `{"turn":` + goodTurn + `}`,
		func(v string) string { return `{"id":{{id}},` + field("result", v) + `"z":0}` },
		map[string]string{"object": Read}},
	{"turn", "turn/start", "object", goodTurn,
		func(v string) string { return `{"id":{{id}},"result":{` + field("turn", v) + `"z":0}}` },
		map[string]string{"object": Read}},
	{"userAgent", "initialize", "string", `"someclient/0.174.0 (Linux)"`,
		func(v string) string { return `{"id":{{id}},"result":{` + field("userAgent", v) + `"z":0}}` },
		map[string]string{"string": Read}},
	{"thread", "thread/read", "object", goodThread,
		func(v string) string { return `{"id":{{id}},"result":{` + field("thread", v) + `"z":0}}` },
		map[string]string{"object": Read}},
	{"the thread's id", "thread/read", "string", `"{{thread}}"`,
		func(v string) string {
			return `{"id":{{id}},"result":{"thread":{` + field("id", v) + `"status":{"type":"idle"}}}}`
		},
		map[string]string{"string": Read}},
	{"the thread's status", "thread/read", "object", `{"type":"idle"}`,
		func(v string) string {
			return `{"id":{{id}},"result":{"thread":{"id":"{{thread}}",` + field("status", v) + `"z":0}}}`
		},
		map[string]string{"object": Read}},
	{"the status's type", "thread/read", "string", `"idle"`,
		func(v string) string {
			return `{"id":{{id}},"result":{"thread":{"id":"{{thread}}","status":{` + field("type", v) + `"z":0}}}}`
		},
		map[string]string{"string": Read}},
}

// edges are cells of a member's own kind whose value is not the known one,
// and the forms the kinds do not reach.
var edges = []Cell{
	{"id", "another number", "turn/start", `{"id":999,"result":{"turn":` + goodTurn + `}}`, Skipped},
	{"id", "a fraction of ours", "turn/start", `{"id":{{id}}.5,"result":{"turn":` + goodTurn + `}}`, Skipped},
	{"the error's code", "a fraction", "turn/start", `{"id":{{id}},"error":{"code":-32603.5}}`, Form},
	{"error and result", "together", "turn/start", `{"id":{{id}},"error":{"code":-32603},"result":{"turn":` + goodTurn + `}}`, Form},
	{"result", "named twice", "turn/start", `{"id":{{id}},"result":{"turn":` + goodTurn + `},"result":{"turn":` + goodTurn + `}}`, Form},
	{"the message", "not JSON", "turn/start", `{"id":{{id}},`, Form},
	{"the thread's id", "another thread", "thread/read", `{"id":{{id}},"result":{"thread":{"id":"U","status":{"type":"idle"}}}}`, Form},
	{"the status's type", "an unknown type", "thread/read", `{"id":{{id}},"result":{"thread":{"id":"{{thread}}","status":{"type":"sleeping"}}}}`, Form},
	{"the message", "a form feed before a refusal", "turn/start", "\f" + refusal, Form},
	{"the message", "a vertical tab before a refusal", "turn/start", "\v" + refusal, Form},
	{"the message", "a NUL before a refusal", "turn/start", "\x00" + refusal, Form},
	{"the message", "a form feed before a turn", "turn/start", "\f" + `{"id":{{id}},"result":{"turn":` + goodTurn + `}}`, Form},
	{"the message", "JSON's whitespace around a refusal", "turn/start", " \t\r\n" + refusal + "\n ", Refusal},
	{"the message", "JSON's whitespace inside", "turn/start", "{ \"id\" :\t{{id}} ,\r\n \"result\" : { \"turn\" : " + goodTurn + " } }", Read},
	{"the message", "invalid UTF-8 in a string not read, beside idle", "thread/read", "{\"id\":{{id}},\"result\":{\"thread\":{\"id\":\"{{thread}}\",\"preview\":\"a\xffb\",\"status\":{\"type\":\"idle\"}}}}", Form},
	{"the message", "invalid UTF-8 in a member not read, beside a turn", "turn/start", "{\"id\":{{id}},\"result\":{\"turn\":{\"id\":\"u1\",\"note\":\"\xc3\x28\"}}}", Form},
	{"the message", "invalid UTF-8 in a member not read, beside a refusal", "turn/start", "{\"id\":{{id}},\"error\":{\"code\":-32603,\"message\":\"\xed\xa0\x80\"}}", Form},
	{"the message", "invalid UTF-8 in a member not read, beside a userAgent", "initialize", "{\"id\":{{id}},\"result\":{\"userAgent\":\"c/0.174.0\",\"codexHome\":\"\xff\"}}", Form},
	{"userAgent", "a string with invalid UTF-8", "initialize", "{\"id\":{{id}},\"result\":{\"userAgent\":\"c/0.174.0\xfe\"}}", Form},
	{"the message", "valid UTF-8 beyond ASCII in a member not read", "thread/read", `{"id":{{id}},"result":{"thread":{"id":"{{thread}}","preview":"é – 漢字 🙂","status":{"type":"idle"}}}}`, Read},
	{"the status's type", "named twice", "thread/read", `{"id":{{id}},"result":{"thread":{"id":"{{thread}}","status":{"type":"active","type":"idle"}}}}`, Form},
}

// Cells is the form table: every member the client reads against every
// kind of JSON value, and the edges.
func Cells() []Cell {
	var out []Cell
	for _, r := range rows {
		for _, k := range Kinds {
			v := k.Value
			if k.Name == r.kind {
				v = r.good
			}
			want, ok := r.want[k.Name]
			if !ok {
				want = Form
			}
			out = append(out, Cell{Member: r.member, Kind: k.Name, Method: r.method, Message: r.msg(v), Want: want})
		}
	}
	return append(out, edges...)
}
