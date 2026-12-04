package query

import (
	"maps"
	"time"

	"github.com/prometheus/prometheus/promql/parser"
)

// allowedFunctions is the PromQL subset Ulmetry supports (see PLAN.md). The
// parser rejects any other function at parse time, with a normal
// "unknown function" error.
var allowedFunctions = []string{
	"rate", "irate", "increase",
	"avg_over_time", "min_over_time", "max_over_time", "sum_over_time",
	"count_over_time", "last_over_time", "quantile_over_time",
	"histogram_quantile",
	"abs", "ceil", "floor", "round", "clamp", "clamp_min", "clamp_max",
	"vector", // constant lines, e.g. a threshold marker
}

// allowedAggregations are the aggregation operators the subset allows.
var allowedAggregations = map[parser.ItemType]bool{
	parser.SUM: true, parser.AVG: true, parser.MIN: true, parser.MAX: true,
	parser.COUNT: true, parser.QUANTILE: true, parser.TOPK: true, parser.BOTTOMK: true,
}

// maxSelectorRange bounds the [range] of one matrix selector, so a single
// expression can't make every step read a month of raw data.
const maxSelectorRange = 24 * time.Hour

func newRestrictedParser() parser.Parser {
	fns := make(map[string]*parser.Function, len(allowedFunctions))
	all := maps.Clone(parser.Functions)
	for _, name := range allowedFunctions {
		if f, ok := all[name]; ok {
			fns[name] = f
		}
	}
	return parser.NewParser(parser.Options{Functions: fns})
}

// check parses q and walks its syntax tree, rejecting what the subset does
// not allow: subqueries, the @ modifier, other aggregations and over-long
// selector ranges.
func (e *Engine) check(q string) error {
	expr, err := e.parser.ParseExpr(q)
	if err != nil {
		return badRequest("%v", err)
	}
	var walkErr error
	// Inspect calls the function for every node in the tree; returning an
	// error stops the walk early.
	parser.Inspect(expr, func(node parser.Node, _ []parser.Node) error {
		switch n := node.(type) {
		case *parser.SubqueryExpr:
			walkErr = badRequest("subqueries are not supported")
		case *parser.AggregateExpr:
			if !allowedAggregations[n.Op] {
				walkErr = badRequest("aggregation %q is not supported", n.Op.String())
			}
		case *parser.VectorSelector:
			if n.Timestamp != nil || n.StartOrEnd != 0 {
				walkErr = badRequest("the @ modifier is not supported")
			}
		case *parser.MatrixSelector:
			if n.Range > maxSelectorRange {
				walkErr = badRequest("range [%s] is too long (max %s)", n.Range, maxSelectorRange)
			}
		}
		return walkErr
	})
	return walkErr
}
