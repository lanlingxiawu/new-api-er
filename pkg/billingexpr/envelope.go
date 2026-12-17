package billingexpr

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/expr-lang/expr/ast"
	"github.com/expr-lang/expr/parser"
)

const maxDynamicTimeSamples = 64

// DynamicBranch describes one reachable pricing leaf (or len-tiered standard
// subtree) inside a structured dynamic expression along with its multiplier bounds.
// BoundsProven is false when those extremes may be unreachable together. Callers
// must not treat an unproven MinMultiplier or MaxMultiplier as a witnessed price.
type DynamicBranch struct {
	Name          string
	Kind          string // "token" or "request"
	Standard      *StandardAnalysis
	FixedPrice    *float64
	MinMultiplier float64
	MaxMultiplier float64
	MinLabel      string
	MaxLabel      string
	BoundsProven  bool
}

// DynamicTimeSample is a deterministic wall-clock point extracted from a pure
// time-based expression AST so two time-based expressions can be compared at
// identical timestamps.
type DynamicTimeSample struct {
	At    time.Time
	Label string
}

// DynamicEnvelope holds management-side bounds for structured dynamic pricing
// expressions (probe/time multiplier rules and probe/time branch trees). It
// never reads or writes the relay compilation cache.
type DynamicEnvelope struct {
	Kind        string // "token", "request", or "mixed"
	Branches    []DynamicBranch
	TimeOnly    bool
	TimeSamples []DynamicTimeSample
	root        ast.Node
}

// AnalyzeFixedRequest proves source is a pure static per-request expression of
// the form tier(name, fixed(amount)) with no branches, image_count, or request
// multipliers.
func AnalyzeFixedRequest(source string) (float64, bool) {
	if len(source) > 32768 || strings.Contains(source, "|||") {
		return 0, false
	}
	source = strings.TrimSpace(source)
	if source == "" {
		return 0, false
	}
	if !supportedEnvelopeVersion(source) {
		return 0, false
	}
	_, body := ParseExprVersion(source)
	tree, err := parser.Parse(body)
	if err != nil {
		return 0, false
	}
	amount, _, ok := parseFixedRequestLeaf(tree.Node)
	return amount, ok
}

// AnalyzeDynamicEnvelope extracts conservative min/max pricing bounds from
// structured dynamic expressions (base pricing multiplied by probe/time rules
// or branched over probe/time conditions). Pure static expressions return an
// error so callers keep using AnalyzeStandard / AnalyzeFixedRequest for them.
func AnalyzeDynamicEnvelope(source string) (*DynamicEnvelope, error) {
	if len(source) > 32768 || strings.Contains(source, "|||") {
		return nil, fmt.Errorf("unsupported dynamic expression")
	}
	source = strings.TrimSpace(source)
	if source == "" || !supportedEnvelopeVersion(source) {
		return nil, fmt.Errorf("unsupported dynamic expression")
	}
	_, body := ParseExprVersion(source)
	tree, err := parser.Parse(body)
	if err != nil {
		return nil, err
	}
	nodeCount := 0
	ast.Find(tree.Node, func(ast.Node) bool { nodeCount++; return false })
	if nodeCount > 4096 {
		return nil, fmt.Errorf("expression node limit exceeded")
	}
	if _, _, ok := parseFixedRequestLeaf(tree.Node); ok {
		return nil, fmt.Errorf("static fixed expression")
	}
	if _, err := AnalyzeStandard(source); err == nil {
		return nil, fmt.Errorf("static standard expression")
	}

	collector := &envelopeCollector{
		timeOnly:  true,
		timeHints: newTimeHintCollector(),
	}
	if err := collector.visit(tree.Node, nil, 0); err != nil {
		return nil, err
	}
	if len(collector.branches) == 0 || !collector.sawDynamic {
		return nil, fmt.Errorf("not a structured dynamic expression")
	}

	kind := collector.branches[0].Kind
	for _, branch := range collector.branches[1:] {
		if branch.Kind != kind {
			kind = "mixed"
			break
		}
	}

	env := &DynamicEnvelope{
		Kind:     kind,
		Branches: collector.branches,
		TimeOnly: collector.timeOnly,
		root:     tree.Node,
	}
	if env.TimeOnly {
		env.TimeSamples = collector.timeHints.buildSamples(maxDynamicTimeSamples)
	}
	return env, nil
}

// ResolveAt evaluates a TimeOnly DynamicEnvelope at a fixed wall-clock instant
// and returns the active static pricing leaf scaled by the active multipliers
// at that instant.
func (e *DynamicEnvelope) ResolveAt(at time.Time) (DynamicBranch, error) {
	if e == nil || !e.TimeOnly || e.root == nil {
		return DynamicBranch{}, fmt.Errorf("envelope is not time-only")
	}
	return resolveTimeOnlyNode(e.root, at, 1, 0)
}

func supportedEnvelopeVersion(source string) bool {
	if idx := strings.IndexByte(source, ':'); idx > 0 {
		prefix := strings.TrimSpace(source[:idx])
		if strings.HasPrefix(prefix, "v") && len(prefix) > 1 {
			allDigits := true
			for i := 1; i < len(prefix); i++ {
				if prefix[i] < '0' || prefix[i] > '9' {
					allDigits = false
					break
				}
			}
			if allDigits && prefix != "v1" {
				return false
			}
		}
	}
	return true
}

func parseFixedRequestLeaf(node ast.Node) (float64, string, bool) {
	call, ok := node.(*ast.CallNode)
	if !ok {
		return 0, "", false
	}
	callee, ok := call.Callee.(*ast.IdentifierNode)
	if !ok || callee.Value != "tier" || len(call.Arguments) != 2 {
		return 0, "", false
	}
	label, ok := call.Arguments[0].(*ast.StringNode)
	if !ok {
		return 0, "", false
	}
	fixedCall, ok := call.Arguments[1].(*ast.CallNode)
	if !ok {
		return 0, "", false
	}
	fn, ok := fixedCall.Callee.(*ast.IdentifierNode)
	if !ok || fn.Value != "fixed" || len(fixedCall.Arguments) != 1 {
		return 0, "", false
	}
	amount, ok := requestRuleNumber(fixedCall.Arguments[0])
	if !ok || amount < 0 || math.IsNaN(amount) || math.IsInf(amount*1_000_000, 0) {
		return 0, "", false
	}
	return amount, label.Value, true
}

func parseProbeMultiplier(node ast.Node) (cond ast.Node, multiplier float64, fallback float64, timeOnly bool, ok bool) {
	conditional, isCond := node.(*ast.ConditionalNode)
	if !isCond || !conditional.Ternary {
		return nil, 0, 0, false, false
	}
	if !isPureProbeCondition(conditional.Cond) {
		return nil, 0, 0, false, false
	}
	exp1, ok1 := requestRuleNumber(conditional.Exp1)
	exp2, ok2 := requestRuleNumber(conditional.Exp2)
	if !ok1 || !ok2 || exp1 < 0 || exp2 < 0 || math.IsNaN(exp1) || math.IsInf(exp1, 0) || math.IsNaN(exp2) || math.IsInf(exp2, 0) {
		return nil, 0, 0, false, false
	}
	if exp2 != 1 && exp1 != 1 {
		return nil, 0, 0, false, false
	}
	return conditional.Cond, exp1, exp2, isTimeOnlyCondition(conditional.Cond), true
}

func isPureProbeCondition(node ast.Node) bool {
	if !usesRequestProbe(node) || containsPricingMarker(node) {
		return false
	}
	valid := true
	ast.Find(node, func(n ast.Node) bool {
		if id, ok := n.(*ast.IdentifierNode); ok {
			switch id.Value {
			case "p", "c", "len", "cr", "cc", "cc1h", "cc12h", "img", "img_cr", "img_o", "ai", "ao", "image_count", "u", "tier", "fixed", requestRuleTraceFunction, requestRuleTraceIntFunction:
				valid = false
				return true
			}
		}
		return false
	})
	return valid
}

func isTimeOnlyCondition(node ast.Node) bool {
	if !isPureProbeCondition(node) {
		return false
	}
	hasTime := false
	valid := true
	ast.Find(node, func(n ast.Node) bool {
		switch part := n.(type) {
		case *ast.IdentifierNode:
			switch part.Value {
			case "hour", "minute", "weekday", "month", "day":
				hasTime = true
			case "true", "false":
			default:
				valid = false
				return true
			}
		case *ast.CallNode:
			callee, ok := part.Callee.(*ast.IdentifierNode)
			if !ok || len(part.Arguments) != 1 {
				valid = false
				return true
			}
			switch callee.Value {
			case "hour", "minute", "weekday", "month", "day":
				if _, isStr := part.Arguments[0].(*ast.StringNode); !isStr {
					valid = false
					return true
				}
			default:
				valid = false
				return true
			}
		case *ast.BinaryNode:
			switch part.Operator {
			case "&&", "||", "and", "or", "==", "!=", "<", "<=", ">", ">=":
			default:
				valid = false
				return true
			}
		case *ast.UnaryNode:
			switch part.Operator {
			case "!", "not", "-":
			default:
				valid = false
				return true
			}
		case *ast.IntegerNode, *ast.FloatNode, *ast.StringNode, *ast.BoolNode:
		default:
			valid = false
			return true
		}
		return false
	})
	return valid && hasTime
}

type envelopeCollector struct {
	branches   []DynamicBranch
	sawDynamic bool
	timeOnly   bool
	timeHints  *timeHintCollector
}

type multiplierConstraint struct {
	key       string
	vars      map[string]bool
	whenTrue  float64
	whenFalse float64
	opaque    bool
}

func (c *envelopeCollector) visit(node ast.Node, constraints []multiplierConstraint, depth int) error {
	if depth > 64 || len(c.branches) >= 128 {
		return fmt.Errorf("expression limit exceeded")
	}

	if binary, ok := node.(*ast.BinaryNode); ok && binary.Operator == "*" {
		if cond, m1, m2, tOnly, isMul := parseProbeMultiplier(binary.Right); isMul {
			return c.applyMultiplier(binary.Left, cond, m1, m2, tOnly, constraints, depth)
		}
		if cond, m1, m2, tOnly, isMul := parseProbeMultiplier(binary.Left); isMul {
			return c.applyMultiplier(binary.Right, cond, m1, m2, tOnly, constraints, depth)
		}
	}

	if conditional, ok := node.(*ast.ConditionalNode); ok && isPureProbeCondition(conditional.Cond) {
		c.sawDynamic = true
		if isTimeOnlyCondition(conditional.Cond) {
			c.timeHints.collect(conditional.Cond)
		} else {
			c.timeOnly = false
		}
		if err := c.visit(conditional.Exp1, constraints, depth+1); err != nil {
			return err
		}
		return c.visit(conditional.Exp2, constraints, depth+1)
	}

	minMul, maxMul, minLabels, maxLabels, proven := multiplierBounds(constraints)
	if amount, name, ok := parseFixedRequestLeaf(node); ok {
		price := amount
		c.branches = append(c.branches, DynamicBranch{
			Name:          name,
			Kind:          "request",
			FixedPrice:    &price,
			MinMultiplier: minMul,
			MaxMultiplier: maxMul,
			MinLabel:      formatEnvelopeLabel(name, minLabels),
			MaxLabel:      formatEnvelopeLabel(name, maxLabels),
			BoundsProven:  proven,
		})
		return nil
	}

	analysis := &StandardAnalysis{SchemaVersion: 1, UsedVars: map[string]bool{}}
	if err := analysis.visitStandard(node, 0, math.MaxInt64, depth); err != nil {
		return err
	}
	sort.Slice(analysis.Segments, func(i, j int) bool { return analysis.Segments[i].Min < analysis.Segments[j].Min })
	branchName := ""
	if len(analysis.Segments) == 1 {
		branchName = analysis.Segments[0].Name
	}
	c.branches = append(c.branches, DynamicBranch{
		Name:          branchName,
		Kind:          "token",
		Standard:      analysis,
		MinMultiplier: minMul,
		MaxMultiplier: maxMul,
		MinLabel:      formatEnvelopeLabel(branchName, minLabels),
		MaxLabel:      formatEnvelopeLabel(branchName, maxLabels),
		BoundsProven:  proven,
	})
	return nil
}

func (c *envelopeCollector) applyMultiplier(target, cond ast.Node, m1, m2 float64, tOnly bool, constraints []multiplierConstraint, depth int) error {
	c.sawDynamic = true
	if tOnly {
		c.timeHints.collect(cond)
	} else {
		c.timeOnly = false
	}
	key, vars, ok := probeConditionIdentity(cond)
	next := append(append([]multiplierConstraint(nil), constraints...), multiplierConstraint{
		key: key, vars: vars, whenTrue: m1, whenFalse: m2, opaque: !ok,
	})
	return c.visit(target, next, depth+1)
}

// multiplierBounds folds probe multipliers that share a condition, and multiplies
// groups whose probe variables are disjoint. Overlapping but non-identical
// conditions are left unproven so an unreachable combination is not reported
// as a witnessed price.
func multiplierBounds(constraints []multiplierConstraint) (minMul, maxMul float64, minLabels, maxLabels []string, proven bool) {
	if len(constraints) == 0 {
		return 1, 1, nil, nil, true
	}
	type group struct {
		whenTrue  float64
		whenFalse float64
		vars      map[string]bool
		parts     []multiplierConstraint
	}
	order := make([]string, 0, len(constraints))
	groups := make(map[string]*group, len(constraints))
	for _, constraint := range constraints {
		if constraint.opaque {
			return 1, 1, nil, nil, false
		}
		current, ok := groups[constraint.key]
		if !ok {
			current = &group{whenTrue: 1, whenFalse: 1, vars: map[string]bool{}}
			groups[constraint.key] = current
			order = append(order, constraint.key)
		}
		current.whenTrue *= constraint.whenTrue
		current.whenFalse *= constraint.whenFalse
		for variable := range constraint.vars {
			current.vars[variable] = true
		}
		current.parts = append(current.parts, constraint)
	}
	for i := 0; i < len(order); i++ {
		for j := i + 1; j < len(order); j++ {
			if probeVarsOverlap(groups[order[i]].vars, groups[order[j]].vars) {
				return 1, 1, nil, nil, false
			}
		}
	}
	minMul, maxMul = 1, 1
	for _, key := range order {
		current := groups[key]
		groupMin := min(current.whenTrue, current.whenFalse)
		groupMax := max(current.whenTrue, current.whenFalse)
		minMul *= groupMin
		maxMul *= groupMax
		if len(current.parts) == 1 {
			low := min(current.parts[0].whenTrue, current.parts[0].whenFalse)
			high := max(current.parts[0].whenTrue, current.parts[0].whenFalse)
			if low < 1 {
				minLabels = append(minLabels, "×"+formatMultiplier(low))
			}
			if high > 1 {
				maxLabels = append(maxLabels, "×"+formatMultiplier(high))
			}
			continue
		}
		if groupMin < 1 {
			minLabels = append(minLabels, "×"+formatMultiplier(groupMin))
		}
		if groupMax > 1 {
			maxLabels = append(maxLabels, "×"+formatMultiplier(groupMax))
		}
	}
	return minMul, maxMul, minLabels, maxLabels, true
}

func probeVarsOverlap(left, right map[string]bool) bool {
	for variable := range left {
		if right[variable] {
			return true
		}
	}
	return false
}

func probeConditionIdentity(node ast.Node) (string, map[string]bool, bool) {
	vars := map[string]bool{}
	var b strings.Builder
	if !writeProbeNode(&b, vars, node) {
		return "", nil, false
	}
	return b.String(), vars, true
}

func writeProbeNode(b *strings.Builder, vars map[string]bool, node ast.Node) bool {
	switch part := node.(type) {
	case *ast.BinaryNode:
		b.WriteByte('(')
		if !writeProbeNode(b, vars, part.Left) {
			return false
		}
		b.WriteString(part.Operator)
		if !writeProbeNode(b, vars, part.Right) {
			return false
		}
		b.WriteByte(')')
		return true
	case *ast.UnaryNode:
		b.WriteString(part.Operator)
		return writeProbeNode(b, vars, part.Node)
	case *ast.CallNode:
		callee, ok := part.Callee.(*ast.IdentifierNode)
		if !ok || len(part.Arguments) != 1 {
			return false
		}
		arg, ok := part.Arguments[0].(*ast.StringNode)
		if !ok {
			return false
		}
		b.WriteString(callee.Value)
		b.WriteByte('(')
		b.WriteString(strconv.Quote(arg.Value))
		b.WriteByte(')')
		vars[callee.Value+":"+arg.Value] = true
		return true
	case *ast.IdentifierNode:
		b.WriteString(part.Value)
		return true
	case *ast.StringNode:
		b.WriteString(strconv.Quote(part.Value))
		return true
	case *ast.IntegerNode:
		b.WriteString(strconv.Itoa(part.Value))
		return true
	case *ast.FloatNode:
		b.WriteString(strconv.FormatFloat(part.Value, 'g', -1, 64))
		return true
	case *ast.BoolNode:
		if part.Value {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
		return true
	default:
		return false
	}
}

func formatMultiplier(value float64) string {
	return strconv.FormatFloat(value, 'f', -1, 64)
}

func formatEnvelopeLabel(branchName string, mulLabels []string) string {
	parts := make([]string, 0, 1+len(mulLabels))
	if branchName != "" && branchName != "standard" && branchName != "default" && branchName != "request" {
		parts = append(parts, branchName)
	}
	parts = append(parts, mulLabels...)
	return strings.Join(parts, " ")
}

func resolveTimeOnlyNode(node ast.Node, at time.Time, multiplier float64, depth int) (DynamicBranch, error) {
	if depth > 64 {
		return DynamicBranch{}, fmt.Errorf("expression depth exceeded")
	}
	if binary, ok := node.(*ast.BinaryNode); ok && binary.Operator == "*" {
		if cond, m1, m2, tOnly, isMul := parseProbeMultiplier(binary.Right); isMul && tOnly {
			matched, err := evalTimeCondition(cond, at)
			if err != nil {
				return DynamicBranch{}, err
			}
			chosen := m2
			if matched {
				chosen = m1
			}
			return resolveTimeOnlyNode(binary.Left, at, multiplier*chosen, depth+1)
		}
		if cond, m1, m2, tOnly, isMul := parseProbeMultiplier(binary.Left); isMul && tOnly {
			matched, err := evalTimeCondition(cond, at)
			if err != nil {
				return DynamicBranch{}, err
			}
			chosen := m2
			if matched {
				chosen = m1
			}
			return resolveTimeOnlyNode(binary.Right, at, multiplier*chosen, depth+1)
		}
	}
	if conditional, ok := node.(*ast.ConditionalNode); ok && isTimeOnlyCondition(conditional.Cond) {
		matched, err := evalTimeCondition(conditional.Cond, at)
		if err != nil {
			return DynamicBranch{}, err
		}
		if matched {
			return resolveTimeOnlyNode(conditional.Exp1, at, multiplier, depth+1)
		}
		return resolveTimeOnlyNode(conditional.Exp2, at, multiplier, depth+1)
	}
	if amount, name, ok := parseFixedRequestLeaf(node); ok {
		scaled := amount * multiplier
		return DynamicBranch{
			Name:          name,
			Kind:          "request",
			FixedPrice:    &scaled,
			MinMultiplier: 1,
			MaxMultiplier: 1,
			MinLabel:      name,
			MaxLabel:      name,
			BoundsProven:  true,
		}, nil
	}
	analysis := &StandardAnalysis{SchemaVersion: 1, UsedVars: map[string]bool{}}
	if err := analysis.visitStandard(node, 0, math.MaxInt64, depth); err != nil {
		return DynamicBranch{}, err
	}
	sort.Slice(analysis.Segments, func(i, j int) bool { return analysis.Segments[i].Min < analysis.Segments[j].Min })
	if multiplier != 1 {
		for i := range analysis.Segments {
			for key, price := range analysis.Segments[i].Prices {
				analysis.Segments[i].Prices[key] = price * multiplier
			}
		}
	}
	name := ""
	if len(analysis.Segments) == 1 {
		name = analysis.Segments[0].Name
	}
	return DynamicBranch{
		Name:          name,
		Kind:          "token",
		Standard:      analysis,
		MinMultiplier: 1,
		MaxMultiplier: 1,
		MinLabel:      name,
		MaxLabel:      name,
		BoundsProven:  true,
	}, nil
}

func evalTimeCondition(node ast.Node, at time.Time) (bool, error) {
	switch part := node.(type) {
	case *ast.BoolNode:
		return part.Value, nil
	case *ast.UnaryNode:
		if part.Operator == "!" || part.Operator == "not" {
			v, err := evalTimeCondition(part.Node, at)
			return !v, err
		}
	case *ast.BinaryNode:
		switch part.Operator {
		case "&&", "and":
			left, err := evalTimeCondition(part.Left, at)
			if err != nil || !left {
				return false, err
			}
			return evalTimeCondition(part.Right, at)
		case "||", "or":
			left, err := evalTimeCondition(part.Left, at)
			if err != nil || left {
				return left, err
			}
			return evalTimeCondition(part.Right, at)
		case "==", "!=", "<", "<=", ">", ">=":
			left, err := evalTimeScalar(part.Left, at)
			if err != nil {
				return false, err
			}
			right, err := evalTimeScalar(part.Right, at)
			if err != nil {
				return false, err
			}
			switch part.Operator {
			case "==":
				return left == right, nil
			case "!=":
				return left != right, nil
			case "<":
				return left < right, nil
			case "<=":
				return left <= right, nil
			case ">":
				return left > right, nil
			case ">=":
				return left >= right, nil
			}
		}
	}
	return false, fmt.Errorf("unsupported time condition")
}

func evalTimeScalar(node ast.Node, at time.Time) (float64, error) {
	switch part := node.(type) {
	case *ast.IntegerNode:
		return float64(part.Value), nil
	case *ast.FloatNode:
		return part.Value, nil
	case *ast.UnaryNode:
		if part.Operator == "-" {
			v, err := evalTimeScalar(part.Node, at)
			return -v, err
		}
	case *ast.CallNode:
		callee, ok := part.Callee.(*ast.IdentifierNode)
		if !ok || len(part.Arguments) != 1 {
			return 0, fmt.Errorf("unsupported time call")
		}
		tzNode, ok := part.Arguments[0].(*ast.StringNode)
		if !ok {
			return 0, fmt.Errorf("unsupported time zone")
		}
		zoned := timeAtZone(at, tzNode.Value)
		switch callee.Value {
		case "hour":
			return float64(zoned.Hour()), nil
		case "minute":
			return float64(zoned.Minute()), nil
		case "weekday":
			return float64(zoned.Weekday()), nil
		case "month":
			return float64(zoned.Month()), nil
		case "day":
			return float64(zoned.Day()), nil
		}
	}
	return 0, fmt.Errorf("unsupported time scalar")
}

func timeAtZone(at time.Time, tz string) time.Time {
	tz = strings.TrimSpace(tz)
	if tz == "" {
		return at.UTC()
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return at.UTC()
	}
	return at.In(loc)
}

type timeHintCollector struct {
	zones    map[string]bool
	weekdays map[int]bool
	hours    map[int]bool
	minutes  map[int]bool
	months   map[int]bool
	days     map[int]bool
}

func newTimeHintCollector() *timeHintCollector {
	return &timeHintCollector{
		zones:    map[string]bool{},
		weekdays: map[int]bool{},
		hours:    map[int]bool{},
		minutes:  map[int]bool{},
		months:   map[int]bool{},
		days:     map[int]bool{},
	}
}

func (h *timeHintCollector) collect(node ast.Node) {
	ast.Find(node, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallNode); ok && len(call.Arguments) == 1 {
			if callee, ok := call.Callee.(*ast.IdentifierNode); ok {
				switch callee.Value {
				case "hour", "minute", "weekday", "month", "day":
					if tz, ok := call.Arguments[0].(*ast.StringNode); ok {
						name := strings.TrimSpace(tz.Value)
						if name == "" {
							name = "UTC"
						}
						h.zones[name] = true
					}
				}
			}
		}
		if binary, ok := n.(*ast.BinaryNode); ok {
			h.collectComparison(binary.Left, binary.Right)
			h.collectComparison(binary.Right, binary.Left)
		}
		return false
	})
}

func (h *timeHintCollector) collectComparison(callSide, valueSide ast.Node) {
	call, ok := callSide.(*ast.CallNode)
	if !ok || len(call.Arguments) != 1 {
		return
	}
	callee, ok := call.Callee.(*ast.IdentifierNode)
	if !ok {
		return
	}
	raw, ok := standardNumber(valueSide)
	if !ok {
		return
	}
	v := int(math.Floor(raw))
	addNeighbors := func(target map[int]bool, lo, hi int) {
		for _, candidate := range []int{v - 1, v, v + 1} {
			if candidate >= lo && candidate <= hi {
				target[candidate] = true
			}
		}
	}
	switch callee.Value {
	case "weekday":
		addNeighbors(h.weekdays, 0, 6)
	case "hour":
		addNeighbors(h.hours, 0, 23)
	case "minute":
		addNeighbors(h.minutes, 0, 59)
	case "month":
		addNeighbors(h.months, 1, 12)
	case "day":
		addNeighbors(h.days, 1, 31)
	}
}

func (h *timeHintCollector) buildSamples(limit int) []DynamicTimeSample {
	zones := sortedKeys(h.zones)
	if len(zones) == 0 {
		zones = []string{"UTC"}
	}
	weekdays := sortedInts(h.weekdays)
	if len(weekdays) == 0 {
		weekdays = []int{1} // Monday baseline
	}
	hours := sortedInts(h.hours)
	if len(hours) == 0 {
		hours = []int{12}
	}
	minutes := sortedInts(h.minutes)
	if len(minutes) == 0 {
		minutes = []int{0}
	}
	monthsDefaulted := len(h.months) == 0
	months := sortedInts(h.months)
	if len(months) == 0 {
		months = []int{6}
	}
	days := sortedInts(h.days)

	// Pick a reference week in 2026 where Sunday=2026-06-07 .. Saturday=2026-06-13.
	seen := map[int64]bool{}
	samples := make([]DynamicTimeSample, 0, min(limit, 16))
	add := func(zoneName string, at time.Time) {
		if len(samples) >= limit {
			return
		}
		unix := at.Unix()
		if seen[unix] {
			return
		}
		seen[unix] = true
		samples = append(samples, DynamicTimeSample{
			At:    at.UTC(),
			Label: fmt.Sprintf("%s %02d:%02d %s", at.Weekday().String()[:3], at.Hour(), at.Minute(), zoneName),
		})
	}

	for _, zoneName := range zones {
		loc, err := time.LoadLocation(zoneName)
		if err != nil {
			loc = time.UTC
			zoneName = "UTC"
		}
		if len(days) > 0 {
			validDate := func(month, day int) bool {
				at := time.Date(2026, time.Month(month), day, 12, 0, 0, 0, loc)
				return at.Month() == time.Month(month) && at.Day() == day
			}
			addDay := func(month, day int) {
				if !validDate(month, day) {
					return
				}
				for _, hour := range hours {
					for _, minute := range minutes {
						add(zoneName, time.Date(2026, time.Month(month), day, hour, minute, 0, 0, loc))
					}
				}
			}
			covered := map[int]bool{}
			for _, month := range months {
				for _, day := range days {
					if validDate(month, day) {
						covered[day] = true
					}
					addDay(month, day)
				}
			}
			// The default month is June, which has no 31st. A day constraint must
			// still witness every requested calendar day when the expression did
			// not pin the month.
			if monthsDefaulted {
				for _, day := range days {
					if covered[day] {
						continue
					}
					for month := 1; month <= 12; month++ {
						if !validDate(month, day) {
							continue
						}
						addDay(month, day)
						break
					}
				}
			}
			continue
		}
		for _, month := range months {
			// Find first Sunday of the month so weekday offset 0..6 hits the exact weekday.
			first := time.Date(2026, time.Month(month), 1, 0, 0, 0, 0, loc)
			sundayDay := 1 + (7-int(first.Weekday()))%7
			for _, wd := range weekdays {
				day := sundayDay + wd
				for _, hour := range hours {
					for _, minute := range minutes {
						add(zoneName, time.Date(2026, time.Month(month), day, hour, minute, 0, 0, loc))
					}
				}
			}
		}
	}
	return samples
}

func sortedKeys(values map[string]bool) []string {
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func sortedInts(values map[int]bool) []int {
	out := make([]int, 0, len(values))
	for v := range values {
		out = append(out, v)
	}
	sort.Ints(out)
	return out
}
