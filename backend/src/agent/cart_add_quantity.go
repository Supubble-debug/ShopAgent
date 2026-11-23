package agent

import (
	"regexp"
	"strconv"
	"strings"
)

const cartNumberToken = `[+-]?[0-9]+(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?|[零〇一二两三四五六七八九十百千万亿点半几多来]+`
const cartCountUnits = `[个件只台套把支盒瓶双副袋本根块张条枚部对]`

var cartCountPattern = regexp.MustCompile(`(` + cartNumberToken + `)\s*` + cartCountUnits)
var cartNamedCountPattern = regexp.MustCompile(`数量\s*(?:为|是|=|：|:)?\s*(` + cartNumberToken + `)`)
var cartRangeCountPattern = regexp.MustCompile(`(?:` + cartNumberToken + `)\s*[-~～至到]\s*(?:` + cartNumberToken + `)\s*` + cartCountUnits)
var cartPrefixAddPattern = regexp.MustCompile(`(?:往|向|给|在)购物车(?:里|中)?(?:再)?(?:增加|添加|加入|加|添|放)`)

// The absence of a quantity alone defaults to one. Explicit invalid/ambiguous
// quantities never become one. Read only current user text, not numeric history,
// product IDs, screen sizes, prices or ordinal selectors such as 第2个.
func cartAddQuantity(query string) (quantity int, explicit bool, err *toolArgumentError) {
	q := productIDPattern.ReplaceAllString(currentActionQuery(query), "商品")
	fail := func() (int, bool, *toolArgumentError) {
		return 0, true, &toolArgumentError{Code: "invalid_value", Field: "quantity", Reason: "请明确本次要新增的数量（1..2147483647 正整数）；不支持含糊、范围或多个不同数量，请分开说明商品和数量"}
	}
	for _, marker := range []string{"一些", "若干", "大约", "左右", "至少", "最多", "不要", "别加", "如果", "要是"} {
		if strings.Contains(q, marker) {
			return fail()
		}
	}
	if cartRangeCountPattern.MatchString(q) {
		return fail()
	}
	values := []string{}
	for _, m := range cartCountPattern.FindAllStringSubmatchIndex(q, -1) {
		if strings.HasSuffix(strings.TrimSpace(q[:m[0]]), "第") {
			continue
		}
		values = append(values, q[m[2]:m[3]])
	}
	// Quantity assignments may also carry a measure word. Do not count that same
	// value twice: when an assignment is present, it must be the sole quantity.
	named := cartNamedCountPattern.FindAllStringSubmatch(q, -1)
	if len(named) > 0 {
		if len(named) != 1 || len(values) > 1 {
			return fail()
		}
		if len(values) == 1 && values[0] != named[0][1] {
			return fail()
		}
		values = []string{named[0][1]}
	}
	if len(values) == 0 {
		return 1, false, nil
	}
	if len(values) != 1 {
		return fail()
	}
	n, ok := parseCartCount(values[0])
	if !ok || n < 1 || int64(n) > 2147483647 {
		return fail()
	}
	return n, true, nil
}

func parseCartCount(raw string) (int, bool) {
	if n, err := strconv.ParseInt(raw, 10, 32); err == nil {
		return int(n), n > 0
	}
	digits := map[rune]int64{'零': 0, '〇': 0, '一': 1, '二': 2, '两': 2, '三': 3, '四': 4, '五': 5, '六': 6, '七': 7, '八': 8, '九': 9}
	units := map[rune]int64{'十': 10, '百': 100, '千': 1000, '万': 10000, '亿': 100000000}
	var total, section, number int64
	lastUnit := int64(10000)
	lastLarge := int64(1 << 62)
	previousDigit := false
	zero := false
	zeroGap := false
	hadUnit := false
	for i, c := range []rune(raw) {
		if d, ok := digits[c]; ok {
			if d == 0 {
				if i == 0 || zero {
					return 0, false
				}
				zero = true
				zeroGap = true
				previousDigit = false
				continue
			}
			if previousDigit {
				return 0, false
			}
			number = d
			previousDigit = true
			zero = false
			continue
		}
		unit, ok := units[c]
		if !ok || zero {
			return 0, false
		}
		if unit >= 10000 {
			if unit >= lastLarge {
				return 0, false
			}
			part := section + number
			if part == 0 {
				return 0, false
			}
			total += part * unit
			section = 0
			lastLarge = unit
			lastUnit = 10000
		} else {
			if unit >= lastUnit {
				return 0, false
			}
			if number == 0 {
				if i != 0 || unit != 10 {
					return 0, false
				}
				number = 1
			}
			section += number * unit
			lastUnit = unit
		}
		number = 0
		hadUnit = true
		zeroGap = false
		previousDigit = false
	}
	if zero {
		return 0, false
	}
	if hadUnit && number > 0 && lastUnit >= 100 && !zeroGap {
		return 0, false
	}
	n := total + section + number
	return int(n), n > 0 && n <= 2147483647
}
