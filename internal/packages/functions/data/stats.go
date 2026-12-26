package data

import (
	"fmt"
	"math"
	"slices"

	"gonum.org/v1/gonum/mat"
	"gonum.org/v1/gonum/stat"
	"gonum.org/v1/gonum/stat/distuv"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// StatsPackageID is the id of the statistics package. It lives here because it reads items, files of
// rows and fields the same way as the data package. The mathematics come from Gonum.
const StatsPackageID = "fuse/pkg/stats"

// Function ids of the statistics package
const (
	DescribeFunctionID    = "describe"
	HistogramFunctionID   = "histogram"
	CorrelationFunctionID = "correlation"
	RegressionFunctionID  = "regression"
	PredictFunctionID     = "predict"
	TTestFunctionID       = "t-test"
	OutliersFunctionID    = "outliers"
	MatrixFunctionID      = "matrix"
	OptimizeFunctionID    = "optimize"
)

const (
	// maxNumbers caps the numbers held in memory at once, 8 bytes each.
	maxNumbers = 10_000_000
	// maxStatFields caps the columns that are compared with each other.
	maxStatFields = 100

	methodPearson  = "pearson"
	methodSpearman = "spearman"
	methodIQR      = "iqr"
	methodZScore   = "zscore"
)

// NewStats creates the statistics package.
func NewStats(store *files.Store) *workflow.Package {
	return workflow.NewPackage(
		StatsPackageID,
		workflow.NewFunction(DescribeFunctionID, describeMetadata(), large(store, describeItems, "rowsFile")),
		workflow.NewFunction(HistogramFunctionID, histogramMetadata(), large(store, histogram, "rowsFile")),
		workflow.NewFunction(CorrelationFunctionID, correlationMetadata(), large(store, correlation, "rowsFile")),
		workflow.NewFunction(RegressionFunctionID, regressionMetadata(), large(store, regression, "rowsFile")),
		workflow.NewFunction(PredictFunctionID, predictMetadata(), large(store, predict, "rowsFile")),
		workflow.NewFunction(TTestFunctionID, tTestMetadata(), large(store, tTest, "rowsFile")),
		workflow.NewFunction(OutliersFunctionID, outliersMetadata(), large(store, outliers, "rowsFile")),
		workflow.NewFunction(MatrixFunctionID, matrixMetadata(), handler(matrix)),
		workflow.NewFunction(OptimizeFunctionID, optimizeMetadata(), handler(optimize)),
	).Repeatable().Resumable() // with files a function works in its own goroutine
}

// statMetadata is for functions that read items and return figures.
func statMetadata(input, output []workflow.ParameterSchema) workflow.FunctionMetadata {
	return metadata(append(append([]workflow.ParameterSchema{listParam}, largeInput...), input...), output)
}

// numberAt reads a number. found is false for a missing, null or empty value.
func numberAt(item any, field string) (n float64, found bool, err error) {
	v, _ := lookup(item, field)
	if isEmpty(v) {
		return 0, false, nil
	}
	switch v.(type) {
	case int, float64:
		return toFloat(v), true, nil
	}
	return 0, false, fmt.Errorf("%s %w (got %s)", field, errNotNumber, typeName(v))
}

// orNil turns a figure that does not exist, such as the deviation of one number, into null.
func orNil(f float64) any {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return nil
	}
	return f
}

// column is the numbers of one field.
type column struct {
	field   string
	numbers []float64
	missing int
}

func errTooManyNumbers() error {
	return fmt.Errorf("%w: at most %d numbers: use fewer fields, or sample first", ErrStateTooLarge, maxNumbers)
}

// columnSize is the room to set aside for each of n columns, since growing a list copies it.
func columnSize(items *source, n int) int {
	return max(0, min(items.count(), maxNumbers/max(1, n)))
}

// columns reads the numbers of fields. Without fields it takes every field that holds numbers.
func (r *run) columns(items *source, fields []string) ([]*column, int, error) {
	if len(fields) == 0 {
		var err error
		if fields, err = numericFields(items); err != nil {
			return nil, 0, err
		}
	}
	out := make([]*column, len(fields))
	for i, f := range fields {
		out[i] = &column{field: f, numbers: make([]float64, 0, columnSize(items, len(fields)))}
	}
	rows, held := 0, 0
	err := items.each(func(i int, item any) error {
		rows++
		for _, c := range out {
			n, found, err := numberAt(item, c.field)
			if err != nil {
				return fmt.Errorf("item %d: %w", i, err)
			}
			if !found {
				c.missing++
				continue
			}
			if held++; held > maxNumbers {
				return errTooManyNumbers()
			}
			c.numbers = append(c.numbers, n)
		}
		return nil
	})
	return out, rows, err
}

// numericFields finds the fields that hold only numbers, apart from missing values.
func numericFields(items *source) ([]string, error) {
	numeric := map[string]bool{}
	err := items.eachObject(func(_ int, item map[string]any) error {
		for name, v := range item {
			if isEmpty(v) {
				continue
			}
			isNumber := false
			switch v.(type) {
			case int, float64:
				isNumber = true
			}
			if before, seen := numeric[name]; seen {
				isNumber = isNumber && before
			}
			numeric[name] = isNumber
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	out := []string{}
	for name, isNumber := range numeric {
		if isNumber {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	if len(out) > maxStatFields {
		return nil, fmt.Errorf("%w: %d fields hold numbers, at most %d can be used: set fields", ErrInput, len(out), maxStatFields)
	}
	return out, nil
}

func (r *run) statFields(name string, lowest int) ([]string, error) {
	fields, err := r.names(name)
	if err != nil {
		return nil, err
	}
	if len(fields) < lowest || len(fields) > maxStatFields {
		return nil, fmt.Errorf("%w: %s needs from %d to %d field names", ErrInput, name, lowest, maxStatFields)
	}
	for i, f := range fields {
		if slices.Contains(fields[:i], f) {
			return nil, fmt.Errorf("%w: %s has %s twice", ErrInput, name, f)
		}
	}
	return fields, nil
}

func describeMetadata() workflow.FunctionMetadata {
	return statMetadata([]workflow.ParameterSchema{
		param("fields", "[]string", "Fields to describe. Default: every field that holds only numbers", nil),
	}, []workflow.ParameterSchema{
		param("fields", typeList, "For each field: field, count, missing, sum, mean, std, min, p25, median, p75, p95 and max", nil),
		param("count", typeInt, "Number of items", nil),
	})
}

func describeItems(r *run) (map[string]any, error) {
	items, err := r.itemsSource()
	if err != nil {
		return nil, err
	}
	fields, err := r.statFields("fields", 0)
	if err != nil {
		return nil, err
	}
	columns, rows, err := r.columns(items, fields)
	if err != nil {
		return nil, err
	}
	out := make([]any, len(columns))
	for i, c := range columns {
		figures := map[string]any{"field": c.field, "count": len(c.numbers), "missing": c.missing}
		mean, std := stat.MeanStdDev(c.numbers, nil)
		slices.Sort(c.numbers)
		sum := 0.0
		for _, n := range c.numbers {
			sum += n
		}
		for name, f := range map[string]float64{
			"sum": sum, "mean": mean, "std": std,
			"min": quantile(c.numbers, 0), "p25": quantile(c.numbers, 0.25), "median": quantile(c.numbers, 0.5),
			"p75": quantile(c.numbers, 0.75), "p95": quantile(c.numbers, 0.95), "max": quantile(c.numbers, 1),
		} {
			figures[name] = orNil(f)
		}
		out[i] = figures
	}
	return map[string]any{"fields": out, "count": rows}, nil
}

// quantile reads sorted numbers, with a straight line between the two closest ones. This is what
// pandas and spreadsheets do, and none of the kinds in Gonum.
func quantile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return math.NaN()
	}
	at := p * float64(len(sorted)-1)
	low := int(at)
	if low+1 >= len(sorted) {
		return sorted[low]
	}
	return sorted[low] + (at-float64(low))*(sorted[low+1]-sorted[low])
}

func histogramMetadata() workflow.FunctionMetadata {
	return statMetadata([]workflow.ParameterSchema{
		required("field", typeString, "Field with the numbers to count"),
		param("bins", typeInt, "In how many ranges of the same width, from 1 to 1000", 10),
	}, []workflow.ParameterSchema{
		param("bins", typeList, "The ranges, as {from, to, count}. A range holds from and not to, except the last one, which holds both", nil),
		param("count", typeInt, "Number of values counted", nil),
		param("missing", typeInt, "Number of items without a value", nil),
	})
}

func (r *run) oneColumn() (*column, error) {
	items, err := r.itemsSource()
	if err != nil {
		return nil, err
	}
	field, err := r.text("field")
	if err != nil {
		return nil, err
	}
	if field == "" {
		return nil, fmt.Errorf("%w: field is required", ErrInput)
	}
	columns, _, err := r.columns(items, []string{field})
	if err != nil {
		return nil, err
	}
	return columns[0], nil
}

func histogram(r *run) (map[string]any, error) {
	bins, err := r.whole("bins", 10, 1)
	if err != nil {
		return nil, err
	}
	if bins > 1000 {
		return nil, fmt.Errorf("%w: bins must be at most 1000", ErrInput)
	}
	c, err := r.oneColumn()
	if err != nil {
		return nil, err
	}
	out := []any{}
	if len(c.numbers) > 0 {
		low, high := slices.Min(c.numbers), slices.Max(c.numbers)
		if low == high {
			bins = 1
		}
		counts := make([]int, bins)
		width := high/float64(bins) - low/float64(bins)
		for _, n := range c.numbers {
			at := 0
			if width > 0 {
				at = min(int((n-low)/width), bins-1)
			}
			counts[at]++
		}
		for i, count := range counts {
			to := low + float64(i+1)*width
			if i == bins-1 {
				to = high
			}
			out = append(out, map[string]any{"from": low + float64(i)*width, "to": to, "count": count})
		}
	}
	return map[string]any{"bins": out, "count": len(c.numbers), "missing": c.missing}, nil
}

func correlationMetadata() workflow.FunctionMetadata {
	return statMetadata([]workflow.ParameterSchema{
		required("fields", "[]string", "Two or more fields with numbers"),
		param("method", typeString, "pearson (default) looks for a straight line, spearman only for the same order", methodPearson).OneOf(methodPearson, methodSpearman),
	}, []workflow.ParameterSchema{
		param("pairs", typeList, "Each pair of fields, as {a, b, value}, strongest first. value goes from -1 to 1, and is null when a field never changes", nil),
		param("count", typeInt, "Number of items used", nil),
		param("skipped", typeInt, "Items left out because one of the fields has no value", nil),
	})
}

// completeRows reads the items that have a number in every field.
func (r *run) completeRows(items *source, fields []string, each func(row []float64) error) (skipped int, err error) {
	row := make([]float64, len(fields))
	err = items.each(func(i int, item any) error {
		complete := true
		for j, f := range fields {
			n, found, err := numberAt(item, f)
			if err != nil {
				return fmt.Errorf("item %d: %w", i, err)
			}
			row[j], complete = n, complete && found
		}
		if !complete {
			skipped++
			return nil
		}
		return each(row)
	})
	return skipped, err
}

func correlation(r *run) (map[string]any, error) {
	items, err := r.itemsSource()
	if err != nil {
		return nil, err
	}
	fields, err := r.statFields("fields", 2)
	if err != nil {
		return nil, err
	}
	method, err := r.choice("method", methodPearson, methodSpearman)
	if err != nil {
		return nil, err
	}
	columns := make([][]float64, len(fields))
	for i := range columns {
		columns[i] = make([]float64, 0, columnSize(items, len(fields)))
	}
	skipped, err := r.completeRows(items, fields, func(row []float64) error {
		if (len(columns[0])+1)*len(fields) > maxNumbers {
			return errTooManyNumbers()
		}
		for j, n := range row {
			columns[j] = append(columns[j], n)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if method == methodSpearman {
		for j := range columns {
			columns[j] = ranks(columns[j])
		}
	}
	type pair struct {
		a, b  string
		value float64
	}
	pairs := []pair{}
	for i, a := range fields {
		for j := i + 1; j < len(fields); j++ {
			if err := r.ctx.Err(); err != nil {
				return nil, r.timeoutError()
			}
			pairs = append(pairs, pair{a: a, b: fields[j], value: pearson(columns[i], columns[j])})
		}
	}
	strength := func(p pair) float64 {
		if math.IsNaN(p.value) {
			return -1
		}
		return math.Abs(p.value)
	}
	slices.SortStableFunc(pairs, func(x, y pair) int {
		switch a, b := strength(x), strength(y); {
		case a > b:
			return -1
		case a < b:
			return 1
		}
		return 0
	})
	out := make([]any, len(pairs))
	for i, p := range pairs {
		out[i] = map[string]any{"a": p.a, "b": p.b, "value": orNil(p.value)}
	}
	return map[string]any{"pairs": out, "count": len(columns[0]), "skipped": skipped}, nil
}

func pearson(x, y []float64) float64 {
	if len(x) < 2 || slices.Min(x) == slices.Max(x) || slices.Min(y) == slices.Max(y) {
		return math.NaN()
	}
	// Rounding can give 1.0000000000000002.
	return max(-1, min(1, stat.Correlation(x, y, nil)))
}

// ranks replaces each number with its place in order. Equal numbers share the average place.
func ranks(x []float64) []float64 {
	order := make([]int, len(x))
	for i := range order {
		order[i] = i
	}
	slices.SortFunc(order, func(a, b int) int {
		switch {
		case x[a] < x[b]:
			return -1
		case x[a] > x[b]:
			return 1
		}
		return 0
	})
	out := make([]float64, len(x))
	for start := 0; start < len(order); {
		end := start + 1
		for end < len(order) && x[order[end]] == x[order[start]] {
			end++
		}
		for _, i := range order[start:end] {
			out[i] = float64(start+end+1) / 2
		}
		start = end
	}
	return out
}

func regressionMetadata() workflow.FunctionMetadata {
	return statMetadata([]workflow.ParameterSchema{
		required("target", typeString, "Field to explain, e.g. price"),
		required("features", "[]string", "Fields that explain it, e.g. area, rooms"),
	}, []workflow.ParameterSchema{
		param("model", typeObject, "The fitted line, as {target, intercept, coefficients}, for predict", nil),
		param("features", typeList, "For each feature: field, coefficient, stdError, tValue and pValue", nil),
		param("r2", "float64", "Share of the changes of target that the line explains, up to 1", nil),
		param("adjustedR2", "float64", "r2 corrected for the number of features", nil),
		param("residualStd", "float64", "Typical distance between target and the line", nil),
		param("count", typeInt, "Number of items used", nil),
		param("skipped", typeInt, "Items left out because one of the fields has no value", nil),
	})
}

// moments adds up products of centered columns as rows arrive, so a fit needs the same memory for any
// number of rows.
type moments struct {
	n     int
	mean  []float64
	cross *mat.SymDense
	delta []float64
}

func newMoments(size int) *moments {
	return &moments{mean: make([]float64, size), delta: make([]float64, size), cross: mat.NewSymDense(size, nil)}
}

// add is Welford's method, which keeps its precision with large numbers.
func (m *moments) add(row []float64) {
	m.n++
	for i, x := range row {
		m.delta[i] = x - m.mean[i]
		m.mean[i] += m.delta[i] / float64(m.n)
	}
	scale := float64(m.n-1) / float64(m.n)
	for i := range row {
		for j := i; j < len(row); j++ {
			m.cross.SetSym(i, j, m.cross.At(i, j)+scale*m.delta[i]*m.delta[j])
		}
	}
}

func regression(r *run) (map[string]any, error) {
	items, err := r.itemsSource()
	if err != nil {
		return nil, err
	}
	target, err := r.text("target")
	if err != nil {
		return nil, err
	}
	features, err := r.statFields("features", 1)
	if err != nil {
		return nil, err
	}
	if target == "" || slices.Contains(features, target) {
		return nil, fmt.Errorf("%w: target is required and cannot be one of the features", ErrInput)
	}
	sums := newMoments(len(features) + 1)
	skipped, err := r.completeRows(items, append(slices.Clone(features), target), func(row []float64) error {
		sums.add(row)
		return nil
	})
	if err != nil {
		return nil, err
	}
	fit, err := fitLine(sums, features)
	if err != nil {
		return nil, err
	}
	coefficients := map[string]any{}
	for i, f := range features {
		coefficients[f] = fit.coefficients[i]
	}
	return map[string]any{
		"model":    map[string]any{"target": target, "intercept": fit.intercept, "coefficients": coefficients},
		"features": fit.figures, "r2": orNil(fit.r2), "adjustedR2": orNil(fit.adjustedR2), "residualStd": orNil(fit.residualStd),
		"count": sums.n, "skipped": skipped,
	}, nil
}

type lineFit struct {
	coefficients                           []float64
	intercept, r2, adjustedR2, residualStd float64
	figures                                []any
}

// maxCondition is how close to a copy of the others a feature may be before its coefficient means nothing.
const maxCondition = 1e12

// fitLine solves the least squares problem. The last column of sums is the target.
func fitLine(sums *moments, features []string) (*lineFit, error) {
	k := len(features)
	free := sums.n - k - 1
	if free < 0 {
		return nil, fmt.Errorf("%w: %d features need at least %d items with every value, got %d", ErrInput, k, k+1, sums.n)
	}
	// Each feature is scaled to a spread of 1, so that mixing cents and millions costs no precision.
	scale := make([]float64, k)
	for i, f := range features {
		scale[i] = math.Sqrt(sums.cross.At(i, i))
		if scale[i] <= 1e-12*math.Abs(sums.mean[i])*math.Sqrt(float64(sums.n)) {
			return nil, fmt.Errorf("%w: %s has the same value in every item", ErrInput, f)
		}
	}
	xx, xy := mat.NewSymDense(k, nil), mat.NewVecDense(k, nil)
	for i := range k {
		xy.SetVec(i, sums.cross.At(i, k)/scale[i])
		for j := i; j < k; j++ {
			xx.SetSym(i, j, sums.cross.At(i, j)/scale[i]/scale[j])
		}
	}
	var chol mat.Cholesky
	if !chol.Factorize(xx) || chol.Cond() > maxCondition {
		return nil, fmt.Errorf("%w: a feature can be computed from the others: remove one", ErrInput)
	}
	var solved mat.VecDense
	var inverse mat.SymDense
	if err := chol.SolveVecTo(&solved, xy); err != nil {
		return nil, fmt.Errorf("fit: %w", err)
	}
	if err := chol.InverseTo(&inverse); err != nil {
		return nil, fmt.Errorf("fit: %w", err)
	}
	total := sums.cross.At(k, k)
	residual := max(0, total-mat.Dot(&solved, xy))
	fit := &lineFit{coefficients: make([]float64, k), intercept: sums.mean[k], r2: math.NaN(), adjustedR2: math.NaN()}
	if total > 0 {
		fit.r2 = 1 - residual/total
		fit.adjustedR2 = 1 - (1-fit.r2)*float64(sums.n-1)/float64(free)
	}
	fit.residualStd = math.Sqrt(residual / float64(free))
	for i, f := range features {
		fit.coefficients[i] = solved.AtVec(i) / scale[i]
		fit.intercept -= fit.coefficients[i] * sums.mean[i]
		stdError := fit.residualStd * math.Sqrt(inverse.At(i, i)) / scale[i]
		t := fit.coefficients[i] / stdError
		fit.figures = append(fit.figures, map[string]any{
			"field": f, "coefficient": fit.coefficients[i], "stdError": orNil(stdError), "tValue": orNil(t), "pValue": orNil(bothTails(t, float64(free))),
		})
	}
	return fit, nil
}

// bothTails is the chance of a t value at least this far from zero when there is no effect.
func bothTails(t, freedom float64) float64 {
	if math.IsNaN(t) || freedom <= 0 {
		return math.NaN()
	}
	return 2 * distuv.StudentsT{Mu: 0, Sigma: 1, Nu: freedom}.CDF(-math.Abs(t))
}

func predictMetadata() workflow.FunctionMetadata {
	return largeMetadata([]workflow.ParameterSchema{
		required("model", typeObject, "The model output of regression"),
		param("as", typeString, "Field that receives the prediction. Default: predicted_ and the name of the target", nil),
	}, nil)
}

func predict(r *run) (map[string]any, error) {
	items, err := r.itemsSource()
	if err != nil {
		return nil, err
	}
	model, err := r.object("model")
	if err != nil {
		return nil, err
	}
	coefficients, _ := model["coefficients"].(map[string]any)
	intercept, hasIntercept, _ := numberAt(model, "intercept")
	if len(coefficients) == 0 || !hasIntercept {
		return nil, fmt.Errorf("%w: model must be the model output of regression", ErrInput)
	}
	features := sortedKeys(coefficients)
	weights := make([]float64, len(features))
	for i, f := range features {
		switch coefficients[f].(type) {
		case int, float64:
			weights[i] = toFloat(coefficients[f])
		default:
			return nil, fmt.Errorf("%w: the coefficient of %s must be a number", ErrInput, f)
		}
	}
	target, _ := model["target"].(string)
	as, err := r.textOr("as", "predicted_"+lastSegment(target))
	if err != nil {
		return nil, err
	}
	return r.emit(func(add func(any) error) error {
		return items.eachObject(func(i int, item map[string]any) error {
			if _, exists := item[as]; exists {
				return fmt.Errorf("%w: item %d already has a field %s: set as", ErrInput, i, as)
			}
			value, complete := intercept, true
			for j, f := range features {
				n, found, err := numberAt(item, f)
				if err != nil {
					return fmt.Errorf("item %d: %w", i, err)
				}
				value, complete = value+n*weights[j], complete && found
			}
			item[as] = nil // without every feature there is no prediction
			if complete {
				item[as] = orNil(value)
			}
			return add(item)
		})
	})
}

func tTestMetadata() workflow.FunctionMetadata {
	return statMetadata([]workflow.ParameterSchema{
		required("field", typeString, "Field with the numbers to compare"),
		required("groupBy", typeString, "Field that says which group an item is in. It must have two values, e.g. before and after"),
	}, []workflow.ParameterSchema{
		param("groups", typeList, "The two groups, as {group, count, mean, std}", nil),
		param("difference", "float64", "Mean of the second group minus the mean of the first", nil),
		param("tValue", "float64", "The difference in standard errors. Null when it cannot be computed", nil),
		param("freedom", "float64", "Degrees of freedom", nil),
		param("pValue", "float64", "Chance of a difference at least this large when both groups have the same mean. Below 0.05 it is usually called significant", nil),
	})
}

// tTest is Welch's test, which does not assume that both groups vary by the same amount.
func tTest(r *run) (map[string]any, error) {
	items, err := r.itemsSource()
	if err != nil {
		return nil, err
	}
	field, err := r.text("field")
	if err != nil {
		return nil, err
	}
	by, err := r.text("groupBy")
	if err != nil {
		return nil, err
	}
	if field == "" || by == "" {
		return nil, fmt.Errorf("%w: field and groupBy are required", ErrInput)
	}
	type sample struct {
		group any
		sums  *moments
	}
	var samples []*sample
	found := map[string]*sample{}
	err = items.each(func(i int, item any) error {
		n, hasNumber, err := numberAt(item, field)
		if err != nil {
			return fmt.Errorf("item %d: %w", i, err)
		}
		group, _ := lookup(item, by)
		if !hasNumber || isEmpty(group) {
			return nil
		}
		key := keyOf(group)
		s := found[key]
		if s == nil {
			if len(samples) == 2 {
				return fmt.Errorf("%w: %s has more than two values: use filter first", ErrInput, by)
			}
			s = &sample{group: group, sums: newMoments(1)}
			samples, found[key] = append(samples, s), s
		}
		s.sums.add([]float64{n})
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(samples) != 2 {
		return nil, fmt.Errorf("%w: %s must have two values with numbers in %s, found %d", ErrInput, by, field, len(samples))
	}
	groups, squares, parts := make([]any, 2), 0.0, 0.0
	for i, s := range samples {
		n := float64(s.sums.n)
		variance := s.sums.cross.At(0, 0) / (n - 1)
		groups[i] = map[string]any{"group": s.group, "count": s.sums.n, "mean": s.sums.mean[0], "std": orNil(math.Sqrt(variance))}
		squares += variance / n
		parts += variance * variance / (n * n * (n - 1))
	}
	difference := samples[1].sums.mean[0] - samples[0].sums.mean[0]
	t, freedom := difference/math.Sqrt(squares), squares*squares/parts
	if squares == 0 {
		t = math.NaN()
	}
	return map[string]any{
		"groups": groups, "difference": difference, "tValue": orNil(t), "freedom": orNil(freedom), "pValue": orNil(bothTails(t, freedom)),
	}, nil
}

func outliersMetadata() workflow.FunctionMetadata {
	return largeMetadata([]workflow.ParameterSchema{
		required("field", typeString, "Field with the numbers to check"),
		param("method", typeString, "iqr (default) compares with the middle half of the values, zscore with the mean and the standard deviation", methodIQR).OneOf(methodIQR, methodZScore),
		param("factor", "float64", "How far is too far. Default 1.5 for iqr, 3 for zscore", nil),
	}, []workflow.ParameterSchema{
		param("low", "float64", "Items below this are returned", nil),
		param("high", "float64", "Items above this are returned", nil),
	})
}

func outliers(r *run) (map[string]any, error) {
	method, err := r.choice("method", methodIQR, methodZScore)
	if err != nil {
		return nil, err
	}
	factor := map[string]float64{methodIQR: 1.5, methodZScore: 3}[method]
	switch f := r.input.Get("factor").(type) {
	case nil:
	case int, float64:
		factor = toFloat(f)
	default:
		return nil, fmt.Errorf("%w: factor must be a number", ErrInput)
	}
	if !(factor > 0) {
		return nil, fmt.Errorf("%w: factor must be above 0", ErrInput)
	}
	c, err := r.oneColumn()
	if err != nil {
		return nil, err
	}
	var low, high float64
	if method == methodZScore {
		mean, std := stat.MeanStdDev(c.numbers, nil)
		low, high = mean-factor*std, mean+factor*std
	} else {
		slices.Sort(c.numbers)
		q1, q3 := quantile(c.numbers, 0.25), quantile(c.numbers, 0.75)
		low, high = q1-factor*(q3-q1), q3+factor*(q3-q1)
	}
	c.numbers = nil
	items, err := r.itemsSource()
	if err != nil {
		return nil, err
	}
	out, err := r.emit(func(add func(any) error) error {
		return items.each(func(i int, item any) error {
			n, found, err := numberAt(item, c.field)
			if err != nil {
				return fmt.Errorf("item %d: %w", i, err)
			}
			if found && (n < low || n > high) {
				return add(item)
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	out["low"], out["high"] = orNil(low), orNil(high)
	return out, nil
}
