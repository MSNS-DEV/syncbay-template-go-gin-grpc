package inventory

import (
	"strconv"
	"strings"
)

// MaxPriceMinor caps prices at 10^12 minor units (10 billion USD).
const MaxPriceMinor int64 = 1_000_000_000_000

// currencyExponents lists the supported ISO 4217 codes with their number of minor-unit digits.
var currencyExponents = map[string]int{
	"USD": 2, "EUR": 2, "GBP": 2, "CHF": 2, "CAD": 2, "AUD": 2, "NZD": 2, "SEK": 2, "NOK": 2,
	"DKK": 2, "PLN": 2, "CZK": 2, "INR": 2, "PKR": 2, "CNY": 2, "HKD": 2, "SGD": 2, "BRL": 2,
	"MXN": 2, "ZAR": 2, "AED": 2, "TRY": 2, "JPY": 0, "KRW": 0, "HUF": 2, "ILS": 2, "KWD": 3,
	"BHD": 3, "OMR": 3,
}

// NormalizeCurrency upper-cases code and reports whether it is supported.
func NormalizeCurrency(code string) (string, bool) {
	c := strings.ToUpper(strings.TrimSpace(code))
	_, ok := currencyExponents[c]
	return c, ok
}

// CurrencyExponent returns the minor-unit digits of a supported currency (2 when unknown).
func CurrencyExponent(code string) int {
	if e, ok := currencyExponents[code]; ok {
		return e
	}
	return 2
}

// FormatMoney renders minor units as a decimal amount with the currency code, e.g. "1,234.50 USD".
func FormatMoney(amountMinor int64, currency string) string {
	exp := CurrencyExponent(currency)
	neg := amountMinor < 0
	if neg {
		amountMinor = -amountMinor
	}
	div := int64(1)
	for range exp {
		div *= 10
	}
	whole := groupThousands(amountMinor / div)
	out := whole
	if exp > 0 {
		frac := strconv.FormatInt(amountMinor%div, 10)
		out += "." + strings.Repeat("0", exp-len(frac)) + frac
	}
	if neg {
		out = "-" + out
	}
	return out + " " + currency
}

// ParseMoney turns a decimal string such as "12.5" into minor units for currency, without floats.
func ParseMoney(s, currency string) (int64, error) {
	exp := CurrencyExponent(currency)
	s = strings.TrimSpace(s)
	whole, frac, hasDot := strings.Cut(s, ".")
	if whole == "" || strings.ContainsAny(whole, "+-") || (hasDot && (frac == "" || len(frac) > exp)) {
		return 0, Invalid("price", "must be a non-negative amount with at most "+strconv.Itoa(exp)+" decimals")
	}
	for _, r := range whole + frac {
		if r < '0' || r > '9' {
			return 0, Invalid("price", "must be a number")
		}
	}
	frac += strings.Repeat("0", exp-len(frac))
	n, err := strconv.ParseInt(whole+frac, 10, 64)
	if err != nil || n > MaxPriceMinor {
		return 0, Invalid("price", "is too large")
	}
	return n, nil
}

// groupThousands renders 1234567 as "1,234,567".
func groupThousands(n int64) string {
	s := strconv.FormatInt(n, 10)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	var b strings.Builder
	for i, r := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}

// GroupThousands is exported for templates.
func GroupThousands(n int64) string { return groupThousands(n) }

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
