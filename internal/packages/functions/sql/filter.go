package sql

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/open-source-cloud/fuse/internal/datamodel"
)

const (
	maxFilterDepth      = 20
	maxFilterConditions = 500
	maxFilterValues     = 5000
	// maxShownFields is how many names an error about an unknown field lists.
	maxShownFields = 30

	whereAnd  = "and"
	whereOr   = "or"
	whereNot  = "not"
	whereSome = "some"

	mainAlias = "t"
	itemAlias = "i"
)

// ErrBadQuery is wrapped by every mistake in the filter, sort or page asked for
var ErrBadQuery = errors.New("invalid query")

// comparisons are the operators with one value, and their SQL.
var comparisons = map[string]string{"eq": "=", "ne": "<>", "gt": ">", "gte": ">=", "lt": "<", "lte": "<="}

// textMatches are the operators that search inside text, and what goes around the value in LIKE.
var textMatches = map[string][2]string{
	"startsWith": {"", "%"}, "endsWith": {"%", ""}, "contains": {"%", "%"}, "containsIgnoreCase": {"%", "%"},
}

var (
	likeEscapes = strings.NewReplacer("!", "!!", "%", "!%", "_", "!_")
	// sizedDecimal is what fits in the largest MySQL decimal that has 30 digits after the point.
	sizedDecimal = regexp.MustCompile(`^-?[0-9]{1,35}(\.[0-9]{1,30})?$`)
)

func badQuery(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrBadQuery}, args...)...)
}

// filterWriter turns a filter into a condition. Names come from the data model and values are always
// bound. A condition is true or false for a null too, never unknown, so "not" gives every other row.
type filterWriter struct {
	*statement
	table      *modelTable
	conditions int
	values     int
}

// filterScope is what the names of a filter refer to: the fields of a row, or of the items of a list.
type filterScope struct {
	alias   string
	columns []tableColumn
	lists   []childTable
	prefix  []string
}

func (s filterScope) inside(name string) filterScope {
	s.prefix = append(slices.Clone(s.prefix), name)
	return s
}

func (w *filterWriter) where(filter map[string]any, scope filterScope, depth int) error {
	if depth > maxFilterDepth {
		return badQuery("where is nested more than %d levels deep", maxFilterDepth)
	}
	if len(filter) == 0 {
		w.text("TRUE")
		return nil
	}
	names := make([]string, 0, len(filter))
	for name := range filter {
		names = append(names, name)
	}
	sort.Strings(names)
	w.text("(")
	for i, name := range names {
		if i > 0 {
			w.text(" AND ")
		}
		if err := w.entry(name, filter[name], scope, depth); err != nil {
			return err
		}
	}
	w.text(")")
	return nil
}

func (w *filterWriter) entry(name string, value any, scope filterScope, depth int) error {
	switch name {
	case whereAnd, whereOr:
		return w.group(name, value, scope, depth)
	case whereNot:
		inner, ok := value.(map[string]any)
		if !ok || len(inner) == 0 {
			return badQuery("not takes an object with conditions")
		}
		w.text("NOT ")
		return w.where(inner, scope, depth+1)
	}
	full := strings.Join(append(slices.Clone(scope.prefix), name), ".")
	for _, c := range scope.columns {
		if len(c.field.Path) > 0 && c.field.Name() == full {
			return w.field(c, full, value, scope.alias)
		}
	}
	for _, list := range scope.lists {
		if list.list.Name() == full {
			return w.list(list, value, depth)
		}
	}
	object := scope.inside(name)
	if inner, ok := value.(map[string]any); ok && object.isObject() {
		return w.where(inner, object, depth+1)
	}
	return badQuery("where has the unknown field %s. The fields are %s", full, scope.names())
}

func (s filterScope) isObject() bool {
	return slices.ContainsFunc(s.columns, func(c tableColumn) bool { return datamodel.HasPrefix(c.field.Path, s.prefix) }) ||
		slices.ContainsFunc(s.lists, func(l childTable) bool { return datamodel.HasPrefix(l.list.Path, s.prefix) })
}

func (s filterScope) names() string {
	names := make([]string, 0, len(s.columns)+len(s.lists))
	for _, c := range s.columns {
		names = append(names, c.field.Name())
	}
	for _, l := range s.lists {
		names = append(names, l.list.Name())
	}
	if len(names) > maxShownFields {
		return strings.Join(names[:maxShownFields], ", ") + " and more"
	}
	return strings.Join(names, ", ")
}

func (w *filterWriter) group(name string, value any, scope filterScope, depth int) error {
	list, ok := value.([]any)
	if !ok || len(list) == 0 {
		return badQuery("%s takes a list with at least one filter", name)
	}
	w.text("(")
	for i, item := range list {
		filter, ok := item.(map[string]any)
		if !ok || len(filter) == 0 {
			return badQuery("each item of %s must be an object with conditions", name)
		}
		if i > 0 {
			w.text(" " + strings.ToUpper(name) + " ")
		}
		if err := w.where(filter, scope, depth+1); err != nil {
			return err
		}
	}
	w.text(")")
	return nil
}

// list looks for an item that fits: {"tags": {"some": {"eq": "new"}}}.
func (w *filterWriter) list(child childTable, value any, depth int) error {
	name := child.list.Name()
	filter, ok := value.(map[string]any)
	some, has := filter[whereSome]
	if !ok || !has || len(filter) != 1 {
		return badQuery(`%s is a list, so its filter is {"some": ...}`, name)
	}
	w.text("EXISTS (SELECT 1 FROM " + w.table.path(child.name) + " " + itemAlias +
		" WHERE " + itemAlias + "." + w.table.quote(w.table.parentColumn()) + " = " + mainAlias + "." + w.table.quote(generatedID) + " AND ")
	if len(child.columns) == 1 && len(child.columns[0].field.Path) == 0 {
		if err := w.field(child.columns[0], name, some, itemAlias); err != nil {
			return err
		}
	} else {
		inner, ok := some.(map[string]any)
		if !ok {
			return badQuery("some of %s takes an object with conditions", name)
		}
		if err := w.where(inner, filterScope{alias: itemAlias, columns: child.columns}, depth+1); err != nil {
			return err
		}
	}
	w.text(")")
	return nil
}

// field writes the conditions on one column. A plain value stands for {"eq": value}.
func (w *filterWriter) field(c tableColumn, name string, value any, alias string) error {
	operators, ok := value.(map[string]any)
	if !ok {
		operators = map[string]any{"eq": value}
	}
	if len(operators) == 0 {
		return badQuery("%s has no condition", name)
	}
	names := make([]string, 0, len(operators))
	for operator := range operators {
		names = append(names, operator)
	}
	sort.Strings(names)
	column := alias + "." + w.table.quote(c.name)
	w.text("(")
	for i, operator := range names {
		if i > 0 {
			w.text(" AND ")
		}
		if w.conditions++; w.conditions > maxFilterConditions {
			return badQuery("where has more than %d conditions", maxFilterConditions)
		}
		if err := w.condition(c.field, column, operator, operators[operator]); err != nil {
			return fmt.Errorf("%w (field %s, operator %s)", err, name, operator)
		}
	}
	w.text(")")
	return nil
}

func (w *filterWriter) condition(f datamodel.Field, column, operator string, value any) error {
	if sign, ok := comparisons[operator]; ok {
		return w.compare(f, column, operator, sign, value)
	}
	if around, ok := textMatches[operator]; ok {
		return w.match(f, column, operator, around, value)
	}
	switch operator {
	case "in", "notIn":
		return w.oneOf(f, column, operator == "in", value)
	case "isNull":
		null, ok := value.(bool)
		if !ok {
			return badQuery("isNull takes true or false")
		}
		w.isNull(column, null)
		return nil
	}
	return badQuery("unknown operator. Use eq, ne, in, notIn, gt, gte, lt, lte, startsWith, endsWith, contains, containsIgnoreCase or isNull")
}

func (w *filterWriter) isNull(column string, null bool) {
	if null {
		w.text(column + " IS NULL")
		return
	}
	w.text(column + " IS NOT NULL")
}

func (w *filterWriter) compare(f datamodel.Field, column, operator, sign string, value any) error {
	equality := operator == "eq" || operator == "ne"
	if value == nil {
		if !equality {
			return badQuery("null can only be compared with eq, ne or isNull")
		}
		w.isNull(column, operator == "eq")
		return nil
	}
	if f.Type == jsonBoolean && !equality {
		return badQuery("true and false have no order")
	}
	w.text("(" + column + " " + sign + " ")
	if err := w.bound(f, value); err != nil {
		return err
	}
	w.orNull(column, operator == "ne")
	return nil
}

// orNull ends a condition so that a null row gives true or false.
func (w *filterWriter) orNull(column string, null bool) {
	if null {
		w.text(" OR " + column + " IS NULL)")
		return
	}
	w.text(" AND " + column + " IS NOT NULL)")
}

func (w *filterWriter) oneOf(f datamodel.Field, column string, in bool, value any) error {
	list, ok := value.([]any)
	if !ok {
		return badQuery("it takes a list of values")
	}
	if len(list) == 0 {
		// Nothing is in an empty list.
		if in {
			w.text("FALSE")
		} else {
			w.text("TRUE")
		}
		return nil
	}
	if in {
		w.text("(" + column + " IN (")
	} else {
		w.text("(" + column + " NOT IN (")
	}
	for i, v := range list {
		if v == nil {
			return badQuery("the list cannot have null, use isNull")
		}
		if i > 0 {
			w.text(", ")
		}
		if err := w.bound(f, v); err != nil {
			return err
		}
	}
	w.text(")")
	w.orNull(column, !in)
	return nil
}

func (w *filterWriter) match(f datamodel.Field, column, operator string, around [2]string, value any) error {
	if _, _, decimal := f.Decimal(); f.Type != jsonString || decimal || f.Format == formatDate || f.Format == formatDateTime || f.Format == formatUUID {
		return badQuery("it only works on text")
	}
	text, ok := value.(string)
	if !ok {
		return badQuery("it takes text")
	}
	if err := w.count(); err != nil {
		return err
	}
	pattern := around[0] + likeEscapes.Replace(text) + around[1]
	if operator == "containsIgnoreCase" {
		w.text("(LOWER(" + column + ") LIKE LOWER(")
		w.value(pattern)
		w.text(")")
	} else {
		w.text("(" + column + " LIKE ")
		w.value(pattern)
	}
	w.text(" ESCAPE '!'")
	w.orNull(column, false)
	return nil
}

func (w *filterWriter) count() error {
	if w.values++; w.values > maxFilterValues {
		return badQuery("where has more than %d values", maxFilterValues)
	}
	return nil
}

// bound writes the place of a value and binds it as the type of the field.
func (w *filterWriter) bound(f datamodel.Field, value any) error {
	if err := w.count(); err != nil {
		return err
	}
	read, err := f.Read(value)
	if err != nil {
		return badQuery("%w", err)
	}
	if _, _, decimal := f.Decimal(); decimal {
		if !sizedDecimal.MatchString(read.(string)) {
			return badQuery("the number has too many digits")
		}
		if w.mysql {
			// MySQL compares a decimal with text as floating point, which is not exact.
			w.text("CAST(")
			w.value(read)
			w.text(" AS DECIMAL(65,30))")
			return nil
		}
		w.value(read)
		return nil
	}
	if read, err = w.table.bindValue(read, f); err != nil {
		return badQuery("%w", err)
	}
	w.value(read)
	return nil
}
