package bridgetool

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"strconv"
	"strings"
)

// CanonicalInput is input with object keys sorted and numbers in one notation, so two spellings of the same call compare equal.
func CanonicalInput(input json.RawMessage) ([]byte, error) {
	decoder := json.NewDecoder(bytes.NewReader(input))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errors.New("tool input must contain one JSON value")
	}
	value, err := normalizeInputNumbers(value)
	if err != nil {
		return nil, err
	}
	return json.Marshal(value)
}

func InputsEqual(left, right json.RawMessage) bool {
	a, err := CanonicalInput(left)
	if err != nil {
		return false
	}
	b, err := CanonicalInput(right)
	return err == nil && bytes.Equal(a, b)
}

func RuntimeInput(input json.RawMessage) (json.RawMessage, error) {
	var value any
	if err := json.Unmarshal(input, &value); err != nil {
		return nil, err
	}
	return json.Marshal(value)
}

func InputNumberContext(input json.RawMessage) string {
	decoder := json.NewDecoder(bytes.NewReader(input))
	decoder.UseNumber()
	var value any
	if decoder.Decode(&value) != nil {
		return ""
	}
	numbers := map[string]string{}
	var visit func(any, string)
	visit = func(value any, path string) {
		switch typed := value.(type) {
		case json.Number:
			runtime, err := RuntimeInput(json.RawMessage(typed))
			if err != nil || !InputsEqual(json.RawMessage(typed), runtime) {
				numbers[path] = string(typed)
			}
		case map[string]any:
			for key, item := range typed {
				visit(item, path+"/"+strings.ReplaceAll(strings.ReplaceAll(key, "~", "~0"), "/", "~1"))
			}
		case []any:
			for index, item := range typed {
				visit(item, path+"/"+strconv.Itoa(index))
			}
		}
	}
	visit(value, "")
	if len(numbers) == 0 {
		return ""
	}
	data, _ := json.Marshal(numbers)
	return "Exact numeric input fields (JSON pointers; number values preserved verbatim): " + string(data)
}

func normalizeInputNumbers(value any) (any, error) {
	switch typed := value.(type) {
	case json.Number:
		text := strings.ToLower(string(typed))
		mantissa, power, hasPower := strings.Cut(text, "e")
		var exponent big.Int
		if hasPower {
			if len(power) > 4096 {
				return nil, errors.New("tool input number exponent is too long")
			}
			if _, ok := exponent.SetString(power, 10); !ok {
				return nil, errors.New("invalid tool input number")
			}
		}
		negative := strings.HasPrefix(mantissa, "-")
		mantissa = strings.TrimPrefix(mantissa, "-")
		whole, fraction, _ := strings.Cut(mantissa, ".")
		digits := strings.TrimLeft(whole+fraction, "0")
		if digits == "" {
			return json.Number("0"), nil
		}
		trimmed := strings.TrimRight(digits, "0")
		var shift big.Int
		shift.SetInt64(int64(len(digits) - len(trimmed) - len(fraction)))
		exponent.Add(&exponent, &shift)
		if negative {
			trimmed = "-" + trimmed
		}
		return json.Number(trimmed + "e" + exponent.String()), nil
	case map[string]any:
		for key, item := range typed {
			converted, err := normalizeInputNumbers(item)
			if err != nil {
				return nil, err
			}
			typed[key] = converted
		}
	case []any:
		for index, item := range typed {
			converted, err := normalizeInputNumbers(item)
			if err != nil {
				return nil, err
			}
			typed[index] = converted
		}
	}
	return value, nil
}
