package ir

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

func TestTypeValue(t *testing.T) {
	enum := []string{"pending", "paid"}
	cases := []struct {
		cat  schema.Category
		in   Value
		want string // canonical text; "" with code set means rejected
		code string
	}{
		{schema.CategoryInteger, NumberValue("42"), "42", ""},
		{schema.CategoryInteger, NumberValue("-9223372036854775808"), "-9223372036854775808", ""},
		{schema.CategoryInteger, NumberValue("9223372036854775808"), "", CodeOutOfRange},
		{schema.CategoryInteger, NumberValue("1.0"), "", CodeTypeMismatch},
		{schema.CategoryInteger, NumberValue("1e2"), "", CodeTypeMismatch},
		{schema.CategoryInteger, StringValue("1"), "", CodeTypeMismatch},
		{schema.CategoryDecimal, NumberValue("12.50"), "12.50", ""},
		{schema.CategoryDecimal, StringValue("0.1"), "0.1", ""},
		{schema.CategoryDecimal, StringValue("-0"), "0", ""},
		{schema.CategoryDecimal, StringValue("123456789012345678901234567890.123456789"), "123456789012345678901234567890.123456789", ""},
		{schema.CategoryDecimal, StringValue("01.5"), "", CodeInvalidValue},
		{schema.CategoryDecimal, StringValue("1."), "", CodeInvalidValue},
		{schema.CategoryDecimal, StringValue("NaN"), "", CodeInvalidValue},
		{schema.CategoryDecimal, NumberValue("1E-3"), "", CodeInvalidValue},
		{schema.CategoryDecimal, StringValue(strings.Repeat("9", MaxDecimalDigits+1)), "", CodeOutOfRange},
		{schema.CategoryDecimal, BoolValue(true), "", CodeTypeMismatch},
		{schema.CategoryFloat, NumberValue("1.50"), "1.5", ""},
		{schema.CategoryFloat, NumberValue("1e3"), "1000", ""},
		{schema.CategoryFloat, NumberValue("1e400"), "", CodeOutOfRange},
		{schema.CategoryFloat, StringValue("1.5"), "", CodeTypeMismatch},
		{schema.CategoryText, StringValue("O'Brien; DROP TABLE x --"), "O'Brien; DROP TABLE x --", ""},
		{schema.CategoryText, NumberValue("1"), "", CodeTypeMismatch},
		{schema.CategoryBoolean, BoolValue(false), "", ""},
		{schema.CategoryBoolean, StringValue("true"), "", CodeTypeMismatch},
		{schema.CategoryDate, StringValue("2024-02-29"), "2024-02-29", ""},
		{schema.CategoryDate, StringValue("2023-02-29"), "", CodeInvalidValue},
		{schema.CategoryDate, StringValue("2024-2-9"), "", CodeInvalidValue},
		{schema.CategoryDate, StringValue("2024-02-29T00:00:00Z"), "", CodeInvalidValue},
		{schema.CategoryTimestamp, StringValue("2024-05-01T08:30:00.120"), "2024-05-01T08:30:00.12", ""},
		{schema.CategoryTimestamp, StringValue("2024-05-01T08:30:00Z"), "", CodeInvalidValue},
		{schema.CategoryTimestamp, StringValue("2024-05-01 08:30:00"), "", CodeInvalidValue},
		{schema.CategoryTimestampTZ, StringValue("2024-05-01T08:30:00-07:00"), "2024-05-01T15:30:00Z", ""},
		{schema.CategoryTimestampTZ, StringValue("2024-05-01T08:30:00.000001Z"), "2024-05-01T08:30:00.000001Z", ""},
		{schema.CategoryTimestampTZ, StringValue("2024-05-01T08:30:00.0000001Z"), "", CodeInvalidValue},
		{schema.CategoryTimestampTZ, StringValue("2024-05-01T08:30:00"), "", CodeInvalidValue},
		{schema.CategoryTimestampTZ, StringValue("2024-13-01T00:00:00Z"), "", CodeInvalidValue},
		{schema.CategoryTime, StringValue("23:59:59.5"), "23:59:59.5", ""},
		{schema.CategoryTime, StringValue("24:00:00"), "", CodeInvalidValue},
		{schema.CategoryInterval, StringValue("p1dt2h"), "P1DT2H", ""},
		{schema.CategoryInterval, StringValue("-PT0.5S"), "-PT0.5S", ""},
		{schema.CategoryInterval, StringValue("P"), "", CodeInvalidValue},
		{schema.CategoryInterval, StringValue("P1DT"), "", CodeInvalidValue},
		{schema.CategoryInterval, StringValue("1 day"), "", CodeInvalidValue},
		{schema.CategoryUUID, StringValue("0F8FAD5B-D9CB-469F-A165-70867728950E"), "0f8fad5b-d9cb-469f-a165-70867728950e", ""},
		{schema.CategoryUUID, StringValue("0f8fad5bd9cb469fa16570867728950e"), "", CodeTypeMismatch},
		{schema.CategoryEnum, StringValue("paid"), "paid", ""},
		{schema.CategoryEnum, StringValue("Paid"), "", CodeInvalidValue},
		{schema.CategoryJSON, StringValue("{}"), "", CodeOpNotSupported},
		{schema.CategoryDate, RelativeValue(Relative{Unit: UnitMonth, Amount: -1}), "", ""},
		{schema.CategoryDate, RelativeValue(Relative{Unit: UnitHour, Amount: -1}), "", CodeInvalidValue},
		{schema.CategoryTimestampTZ, RelativeValue(Relative{Unit: UnitMinute, Amount: -15}), "", ""},
		{schema.CategoryInteger, RelativeValue(Relative{Unit: UnitDay, Amount: 1}), "", CodeTypeMismatch},
	}
	for _, c := range cases {
		v := c.in
		err := typeValue(&v, Type{Category: c.cat, Enum: "shop.order_status"}, enum)
		switch {
		case c.code != "":
			if err == nil || err.code != c.code {
				t.Errorf("%s %+v: got %+v, want %s", c.cat, c.in, err, c.code)
			}
		case err != nil:
			t.Errorf("%s %+v: unexpected %+v", c.cat, c.in, err)
		case c.want != "" && v.Text() != c.want:
			t.Errorf("%s %+v: canonical %q, want %q", c.cat, c.in, v.Text(), c.want)
		}
	}
}

func TestDecimalsNeverUseFloat(t *testing.T) {
	// 0.1 + 0.2 style precision loss must be impossible: the literal text is
	// kept exactly, and emitted as a JSON string.
	v := NumberValue("0.30000000000000000001")
	if err := typeValue(&v, Type{Category: schema.CategoryDecimal}, nil); err != nil {
		t.Fatal(err)
	}
	b, _ := v.MarshalJSON()
	if string(b) != `"0.30000000000000000001"` {
		t.Fatalf("decimal precision lost: %s", b)
	}
}

func TestRelativeResolve(t *testing.T) {
	berlin, _ := LoadTimezone("Europe/Berlin")
	utc, _ := LoadTimezone("UTC")
	// Wednesday 2025-03-26 10:17:42 UTC.
	now := time.Date(2025, 3, 26, 10, 17, 42, 500, time.UTC)
	// Monday 2025-03-31 00:30 Berlin (after the 2025-03-30 DST change).
	afterDST := time.Date(2025, 3, 30, 22, 30, 0, 0, time.UTC)
	cases := []struct {
		r    Relative
		now  time.Time
		loc  *time.Location
		want string
	}{
		{Relative{UnitDay, 0}, now, utc, "2025-03-26T00:00:00Z"},
		{Relative{UnitDay, -30}, now, utc, "2025-02-24T00:00:00Z"},
		{Relative{UnitMinute, -15}, now, utc, "2025-03-26T10:02:00Z"},
		{Relative{UnitHour, 1}, now, utc, "2025-03-26T11:00:00Z"},
		{Relative{UnitWeek, 0}, now, utc, "2025-03-24T00:00:00Z"}, // Monday
		{Relative{UnitWeek, -1}, now, utc, "2025-03-17T00:00:00Z"},
		{Relative{UnitMonth, -1}, now, utc, "2025-02-01T00:00:00Z"},
		{Relative{UnitMonth, -3}, now, utc, "2024-12-01T00:00:00Z"},
		{Relative{UnitQuarter, 0}, now, utc, "2025-01-01T00:00:00Z"},
		{Relative{UnitQuarter, 1}, now, utc, "2025-04-01T00:00:00Z"},
		{Relative{UnitYear, -1}, now, utc, "2024-01-01T00:00:00Z"},
		// Time zone: today in Berlin starts at local midnight.
		{Relative{UnitDay, 0}, now, berlin, "2025-03-26T00:00:00+01:00"},
		// Across DST: "yesterday" is local midnight in winter time, 23h earlier.
		{Relative{UnitDay, 0}, afterDST, berlin, "2025-03-31T00:00:00+02:00"},
		{Relative{UnitDay, -1}, afterDST, berlin, "2025-03-30T00:00:00+01:00"},
		{Relative{UnitWeek, 0}, afterDST, berlin, "2025-03-31T00:00:00+02:00"},
		// Sunday rolls back to the previous Monday.
		{Relative{UnitWeek, 0}, time.Date(2025, 3, 30, 12, 0, 0, 0, time.UTC), utc, "2025-03-24T00:00:00Z"},
	}
	for _, c := range cases {
		got := c.r.Resolve(c.now, c.loc).Format(time.RFC3339)
		if got != c.want {
			t.Errorf("%+v at %s in %s: got %s, want %s", c.r, c.now, c.loc, got, c.want)
		}
	}
}

func TestLoadTimezone(t *testing.T) {
	for _, ok := range []string{"UTC", "Europe/Berlin", "Asia/Kolkata", "America/New_York"} {
		if _, err := LoadTimezone(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "Local", "Mars/Phobos", "../../etc/passwd", strings.Repeat("A", 65)} {
		if _, err := LoadTimezone(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// operatorMatrix pins the capability model. docs/ir/README.md renders the
// same table; TestDocsMatchCapabilities keeps them in sync.
var operatorMatrix = map[schema.Category]string{
	schema.CategoryInteger:     "eq ne lt lte gt gte in not_in is_null is_not_null | count count_distinct sum avg min max",
	schema.CategoryDecimal:     "eq ne lt lte gt gte in not_in is_null is_not_null | count count_distinct sum avg min max",
	schema.CategoryFloat:       "eq ne lt lte gt gte in not_in is_null is_not_null | count count_distinct sum avg min max",
	schema.CategoryInterval:    "eq ne lt lte gt gte in not_in is_null is_not_null | count count_distinct sum avg min max",
	schema.CategoryDate:        "eq ne lt lte gt gte in not_in is_null is_not_null | count count_distinct min max",
	schema.CategoryTimestamp:   "eq ne lt lte gt gte in not_in is_null is_not_null | count count_distinct min max",
	schema.CategoryTimestampTZ: "eq ne lt lte gt gte in not_in is_null is_not_null | count count_distinct min max",
	schema.CategoryTime:        "eq ne lt lte gt gte in not_in is_null is_not_null | count count_distinct min max",
	schema.CategoryText:        "eq ne in not_in contains starts_with ends_with is_null is_not_null | count count_distinct min max",
	schema.CategoryEnum:        "eq ne in not_in is_null is_not_null | count count_distinct min max",
	schema.CategoryBoolean:     "eq ne in not_in is_null is_not_null | count count_distinct",
	schema.CategoryUUID:        "eq ne in not_in is_null is_not_null | count count_distinct",
	schema.CategoryJSON:        "is_null is_not_null | count",
	schema.CategoryBinary:      "is_null is_not_null | count",
	schema.CategoryOther:       "is_null is_not_null | count",
}

func matrixRow(c schema.Category, array bool) string {
	var ops, fns []string
	for _, op := range LeafOperators(c, array) {
		ops = append(ops, string(op))
	}
	for _, fn := range Aggregates(c, array) {
		fns = append(fns, string(fn))
	}
	return strings.Join(ops, " ") + " | " + strings.Join(fns, " ")
}

func TestOperatorMatrix(t *testing.T) {
	for _, c := range schema.AllCategories() {
		want, ok := operatorMatrix[c]
		if !ok {
			t.Fatalf("category %s missing from matrix", c)
		}
		if got := matrixRow(c, false); got != want {
			t.Errorf("%s:\n got %s\nwant %s", c, got, want)
		}
		// Arrays: null checks and count only, whatever the element type.
		if got := matrixRow(c, true); got != "is_null is_not_null | count" {
			t.Errorf("%s[]: %s", c, got)
		}
	}
}

func TestDocsMatchCapabilities(t *testing.T) {
	raw, err := os.ReadFile("../../docs/ir/README.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(raw)
	for _, c := range schema.AllCategories() {
		parts := strings.SplitN(matrixRow(c, false), " | ", 2)
		line := "| " + string(c) + " | " + parts[0] + " | " + parts[1] + " |"
		if !strings.Contains(doc, line) {
			t.Errorf("docs/ir/README.md lacks capability row:\n%s", line)
		}
	}
	for _, code := range append(IssueCodes(), WarnUnstablePagination, WarnFloatEquality, WarnRepeatedValues) {
		if !strings.Contains(doc, "`"+code+"`") {
			t.Errorf("docs/ir/README.md does not document issue code %s", code)
		}
	}
	for _, op := range AllOps() {
		if !strings.Contains(doc, "`"+string(op)+"`") {
			t.Errorf("docs/ir/README.md does not document operator %s", op)
		}
	}
}

func TestAggregateType(t *testing.T) {
	cases := []struct {
		fn   Func
		in   schema.Category
		want Type
	}{
		{FuncCount, schema.CategoryText, Type{Category: schema.CategoryInteger}},
		{FuncCountDistinct, schema.CategoryUUID, Type{Category: schema.CategoryInteger}},
		{FuncSum, schema.CategoryInteger, Type{Category: schema.CategoryDecimal, Nullable: true}},
		{FuncAvg, schema.CategoryInteger, Type{Category: schema.CategoryDecimal, Nullable: true}},
		{FuncSum, schema.CategoryDecimal, Type{Category: schema.CategoryDecimal, Nullable: true}},
		{FuncAvg, schema.CategoryFloat, Type{Category: schema.CategoryFloat, Nullable: true}},
		{FuncSum, schema.CategoryInterval, Type{Category: schema.CategoryInterval, Nullable: true}},
		{FuncMin, schema.CategoryDate, Type{Category: schema.CategoryDate, Nullable: true}},
		{FuncMax, schema.CategoryEnum, Type{Category: schema.CategoryEnum, Enum: "e", Nullable: true}},
	}
	for _, c := range cases {
		if got := AggregateType(c.fn, Type{Category: c.in, Enum: map[bool]string{true: "e"}[c.in == schema.CategoryEnum]}); got != c.want {
			t.Errorf("%s(%s) = %+v, want %+v", c.fn, c.in, got, c.want)
		}
	}
}

// syntheticCatalog covers what the shop fixture lacks: every type category,
// arrays, a one_to_one relationship, a declared relationship and a hidden
// column.
func syntheticCatalog(t *testing.T) *Catalog {
	t.Helper()
	col := func(name string, c schema.Category, nullable bool) schema.Column {
		return schema.Column{Name: name, Type: string(c), Category: c, Nullable: nullable}
	}
	tags := col("tags", schema.CategoryText, true)
	tags.Array = true
	plan := col("plan", schema.CategoryEnum, false)
	plan.Enum = "app.plan"
	s := schema.Snapshot{
		Format: schema.FormatV1,
		Enums:  []schema.Enum{{Schema: "app", Name: "plan", Values: []string{"free", "pro"}}},
		Resources: []schema.Resource{
			{Schema: "app", Name: "accounts", Kind: schema.KindTable,
				Columns: []schema.Column{
					col("id", schema.CategoryUUID, false), col("handle", schema.CategoryText, false), tags,
					col("profile", schema.CategoryJSON, true), col("score", schema.CategoryFloat, true),
					col("balance", schema.CategoryDecimal, false), col("active", schema.CategoryBoolean, false),
					col("opened_on", schema.CategoryDate, false), col("last_login", schema.CategoryTimestamp, true),
					col("wake_time", schema.CategoryTime, true), col("session_len", schema.CategoryInterval, true),
					plan, col("created_at", schema.CategoryTimestampTZ, false), col("avatar", schema.CategoryBinary, true),
				},
				PrimaryKey: &schema.Key{Name: "accounts_pkey", Columns: []string{"id"}}},
			{Schema: "app", Name: "profiles", Kind: schema.KindTable,
				Columns:    []schema.Column{col("account_id", schema.CategoryUUID, false), col("bio", schema.CategoryText, true)},
				PrimaryKey: &schema.Key{Name: "profiles_pkey", Columns: []string{"account_id"}}},
			{Schema: "app", Name: "notes", Kind: schema.KindTable,
				Columns: []schema.Column{col("id", schema.CategoryInteger, false), col("account_ref", schema.CategoryUUID, false),
					col("body", schema.CategoryText, false), col("secret", schema.CategoryText, true)},
				PrimaryKey: &schema.Key{Name: "notes_pkey", Columns: []string{"id"}}},
		},
		Relationships: []schema.Relationship{{Name: "profiles_account_fk", Source: schema.SourceForeignKey,
			From: schema.Endpoint{Resource: "app.profiles", Columns: []string{"account_id"}},
			To:   schema.Endpoint{Resource: "app.accounts", Columns: []string{"id"}}}},
	}
	if err := schema.Normalize(&s); err != nil {
		t.Fatal(err)
	}
	o := schema.Overrides{
		Resources: map[string]schema.ResourceOverride{"app.notes": {Columns: map[string]schema.ColumnOverride{"secret": {Hidden: true}}}},
		DeclaredRelationships: []schema.DeclaredRelationship{{Name: "notes_account", Cardinality: schema.ManyToOne,
			From: schema.Endpoint{Resource: "app.notes", Columns: []string{"account_ref"}},
			To:   schema.Endpoint{Resource: "app.accounts", Columns: []string{"id"}}}},
	}
	if err := schema.ValidateOverrides(&o); err != nil {
		t.Fatal(err)
	}
	e := schema.Merge(s, o, 1, 1)
	if len(e.Issues) > 0 {
		t.Fatalf("merge issues: %+v", e.Issues)
	}
	return NewCatalog(&e)
}

func TestSyntheticSchemaSemantics(t *testing.T) {
	cat := syntheticCatalog(t)
	const profileRel = "app.profiles.profiles_account_fk"
	const notesRel = "app.notes.notes_account"
	row := func(resource, rest string) string {
		return `{"version":"qb.ir/v1","resource":"` + resource + `","limit":5,` + rest + `}`
	}
	sel := `"select":[{"field":{"column":"id"}}]`
	cases := []struct {
		name, raw string
		issue     string // "path code", or "" for valid
		warning   string
	}{
		{"one_to_one reverse projection", row("app.accounts", `"select":[{"field":{"via":[{"relationship":"`+profileRel+`","direction":"reverse"}],"column":"bio"}}]`), "", ""},
		{"many_to_one reverse projection", row("app.accounts", `"select":[{"field":{"via":[{"relationship":"`+notesRel+`","direction":"reverse"}],"column":"body"}}]`), "/select/0/field/via/0 " + CodeInvalidPath, ""},
		{"declared relationship forward", row("app.notes", `"select":[{"field":{"via":[{"relationship":"`+notesRel+`"}],"column":"handle"}}]`), "", ""},
		{"hidden column", row("app.notes", `"select":[{"field":{"column":"secret"}}]`), "/select/0/field/column " + CodeUnknownColumn, ""},
		{"sum through many_to_one", row("app.notes", `"aggregates":[{"fn":"sum","field":{"via":[{"relationship":"`+notesRel+`"}],"column":"balance"},"as":"n"}]`), "", "/aggregates/0 " + WarnRepeatedValues},
		{"avg through many_to_one", row("app.notes", `"aggregates":[{"fn":"avg","field":{"via":[{"relationship":"`+notesRel+`"}],"column":"score"},"as":"n"}]`), "", "/aggregates/0 " + WarnRepeatedValues},
		{"max through many_to_one", row("app.notes", `"aggregates":[{"fn":"max","field":{"via":[{"relationship":"`+notesRel+`"}],"column":"balance"},"as":"n"}]`), "", ""},
		{"count through many_to_one", row("app.notes", `"aggregates":[{"fn":"count","field":{"via":[{"relationship":"`+notesRel+`"}],"column":"balance"},"as":"n"}]`), "", ""},
		{"count_distinct through many_to_one", row("app.notes", `"aggregates":[{"fn":"count_distinct","field":{"via":[{"relationship":"`+notesRel+`"}],"column":"handle"},"as":"n"}]`), "", ""},
		{"sum through one_to_one", row("app.profiles", `"aggregates":[{"fn":"sum","field":{"via":[{"relationship":"`+profileRel+`"}],"column":"balance"},"as":"n"}]`), "", ""},
		{"array eq", row("app.accounts", sel+`,"where":{"op":"eq","field":{"column":"tags"},"value":"x"}`), "/where/op " + CodeOpNotSupported, ""},
		{"array is_null", row("app.accounts", sel+`,"where":{"op":"is_not_null","field":{"column":"tags"}}`), "", ""},
		{"array count", row("app.accounts", `"aggregates":[{"fn":"count","field":{"column":"tags"},"as":"n"}]`), "", ""},
		{"array count_distinct", row("app.accounts", `"aggregates":[{"fn":"count_distinct","field":{"column":"tags"},"as":"n"}]`), "/aggregates/0 " + CodeAggNotSupported, ""},
		{"json filter", row("app.accounts", sel+`,"where":{"op":"eq","field":{"column":"profile"},"value":"{}"}`), "/where/op " + CodeOpNotSupported, ""},
		{"json group", row("app.accounts", `"group_by":[{"field":{"column":"profile"}}]`), "/group_by/0/field " + CodeOpNotSupported, ""},
		{"json sort", row("app.accounts", sel+`,"order_by":[{"field":{"column":"profile"}}]`), "/order_by/0/field " + CodeOpNotSupported, ""},
		{"json projection", row("app.accounts", `"select":[{"field":{"column":"profile"}},{"field":{"column":"avatar"}}]`), "", ""},
		{"binary sort via ref", row("app.accounts", `"select":[{"field":{"column":"avatar"}}],"order_by":[{"ref":"avatar"}]`), "/order_by/0/ref " + CodeOpNotSupported, ""},
		{"float equality warns", row("app.accounts", sel+`,"where":{"op":"eq","field":{"column":"score"},"value":0.5}`), "", "/where " + WarnFloatEquality},
		{"float range does not warn", row("app.accounts", sel+`,"where":{"op":"gt","field":{"column":"score"},"value":0.5}`), "", ""},
		{"uuid canonical", row("app.accounts", sel+`,"where":{"op":"eq","field":{"column":"id"},"value":"0F8FAD5B-D9CB-469F-A165-70867728950E"}`), "", ""},
		{"interval compare", row("app.accounts", sel+`,"where":{"op":"gt","field":{"column":"session_len"},"value":"PT30M"}`), "", ""},
		{"time compare", row("app.accounts", sel+`,"where":{"op":"lt","field":{"column":"wake_time"},"value":"07:30:00"}`), "", ""},
		{"timestamp without tz", row("app.accounts", sel+`,"where":{"op":"gte","field":{"column":"last_login"},"value":"2025-01-01T00:00:00"}`), "", ""},
		{"timestamp rejects offset", row("app.accounts", sel+`,"where":{"op":"gte","field":{"column":"last_login"},"value":"2025-01-01T00:00:00Z"}`), "/where/value " + CodeInvalidValue, ""},
		{"date relative week", row("app.accounts", sel+`,"where":{"op":"gte","field":{"column":"opened_on"},"value":{"relative":{"unit":"week","amount":-2}}}`), "", ""},
		{"date relative hour", row("app.accounts", sel+`,"where":{"op":"gte","field":{"column":"opened_on"},"value":{"relative":{"unit":"hour","amount":-2}}}`), "/where/value " + CodeInvalidValue, ""},
		{"date bucket hour", row("app.accounts", `"group_by":[{"field":{"column":"opened_on"},"bucket":"hour"}]`), "/group_by/0/bucket " + CodeInvalidValue, ""},
		{"timestamp bucket hour", row("app.accounts", `"group_by":[{"field":{"column":"last_login"},"bucket":"hour"}]`), "", ""},
		{"interval sum", row("app.accounts", `"aggregates":[{"fn":"sum","field":{"column":"session_len"},"as":"total"}]`), "", ""},
		{"boolean sum", row("app.accounts", `"aggregates":[{"fn":"sum","field":{"column":"active"},"as":"s"}]`), "/aggregates/0 " + CodeAggNotSupported, ""},
		{"enum min", row("app.accounts", `"aggregates":[{"fn":"min","field":{"column":"plan"},"as":"p"}],"having":{"op":"eq","ref":"p","value":"pro"}`), "", ""},
		{"enum having bad label", row("app.accounts", `"aggregates":[{"fn":"min","field":{"column":"plan"},"as":"p"}],"having":{"op":"eq","ref":"p","value":"gold"}`), "/having/value " + CodeInvalidValue, ""},
		{"sum integer is decimal in having", row("app.notes", `"aggregates":[{"fn":"sum","field":{"column":"id"},"as":"s"}],"having":{"op":"gt","ref":"s","value":"10.5"}`), "", ""},
		{"no primary key ordering warns", row("app.accounts", `"select":[{"field":{"column":"handle"}}],"order_by":[{"field":{"column":"handle"}}],"offset":5`), "", "/order_by " + WarnUnstablePagination},
		{"ordering by pk via ref does not warn", row("app.accounts", `"select":[{"field":{"column":"id"},"as":"account"}],"order_by":[{"ref":"account"}],"offset":5`), "", ""},
		{"exists one hop from accounts", row("app.accounts", sel+`,"where":{"op":"exists","path":[{"relationship":"`+notesRel+`","direction":"reverse"}],"where":{"op":"contains","field":{"column":"body"},"value":"refund"}}`), "", ""},
		{"exists cannot see hidden column", row("app.accounts", sel+`,"where":{"op":"exists","path":[{"relationship":"`+notesRel+`","direction":"reverse"}],"where":{"op":"is_null","field":{"column":"secret"}}}`), "/where/where/field/column " + CodeUnknownColumn, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, res := Check([]byte(c.raw), cat)
			var got string
			if len(res.Issues) > 0 {
				got = res.Issues[0].Path + " " + res.Issues[0].Code
			}
			if got != c.issue || (c.issue == "") != res.Valid || len(res.Issues) > 1 {
				t.Fatalf("issues %+v, want %q", res.Issues, c.issue)
			}
			var warn string
			if len(res.Warnings) > 0 {
				warn = res.Warnings[0].Path + " " + res.Warnings[0].Code
			}
			if warn != c.warning {
				t.Fatalf("warnings %+v, want %q", res.Warnings, c.warning)
			}
		})
	}
}

func TestNullabilityThroughRelationships(t *testing.T) {
	cat := syntheticCatalog(t)
	q, res := Check([]byte(`{"version":"qb.ir/v1","resource":"app.notes","limit":1,"select":[
		{"field":{"via":[{"relationship":"app.notes.notes_account"}],"column":"handle"}},
		{"field":{"column":"body"}}]}`), cat)
	if !res.Valid {
		t.Fatal(res.Issues)
	}
	// handle is NOT NULL, but a declared relationship is not enforced by the
	// database, so the related row may be missing.
	if !q.Select[0].Field.Resolved().Type.Nullable || q.Select[1].Field.Resolved().Type.Nullable {
		t.Fatalf("nullability: %+v %+v", q.Select[0].Field.Resolved(), q.Select[1].Field.Resolved())
	}
	q, res = Check([]byte(`{"version":"qb.ir/v1","resource":"app.accounts","limit":1,"select":[
		{"field":{"via":[{"relationship":"app.profiles.profiles_account_fk","direction":"reverse"}],"column":"account_id"}}]}`), cat)
	if !res.Valid || !q.Select[0].Field.Resolved().Type.Nullable {
		t.Fatalf("reverse one_to_one must be nullable: %+v %+v", res.Issues, q)
	}
}

func TestHiddenAndMissingAreIndistinguishable(t *testing.T) {
	cat := syntheticCatalog(t)
	msg := func(column string) Issue {
		_, res := Check([]byte(`{"version":"qb.ir/v1","resource":"app.notes","limit":1,"select":[{"field":{"column":"`+column+`"}}]}`), cat)
		if len(res.Issues) != 1 {
			t.Fatalf("%s: %+v", column, res.Issues)
		}
		return res.Issues[0]
	}
	hidden, missing := msg("secret"), msg("sekret")
	hidden.Message = strings.Replace(hidden.Message, "secret", "X", 1)
	missing.Message = strings.Replace(missing.Message, "sekret", "X", 1)
	if hidden != missing {
		t.Fatalf("hidden column distinguishable from missing:\n%+v\n%+v", hidden, missing)
	}
	if slices.ContainsFunc([]string{hidden.Message}, func(s string) bool { return strings.Contains(s, "hidden") }) {
		t.Fatal("message mentions hiding")
	}
}
