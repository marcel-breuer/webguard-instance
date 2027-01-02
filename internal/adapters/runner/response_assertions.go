package runner

import (
	"bytes"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"strconv"
	"strings"

	"github.com/marcel-breuer/webguard-instance/internal/domain/monitor"
)

func evaluateResponseAssertions(assertions []monitor.ResponseAssertion, body string, headers http.Header) (bool, int) {
	if len(assertions) > 10 {
		assertions = assertions[:10]
	}
	for index, assertion := range assertions {
		if !evaluateResponseAssertion(assertion, body, headers) {
			return false, index
		}
	}
	return true, -1
}

func evaluateResponseAssertion(assertion monitor.ResponseAssertion, body string, headers http.Header) bool {
	var actual any
	var exists bool
	switch assertion.Source {
	case "json":
		decoder := json.NewDecoder(strings.NewReader(body))
		decoder.UseNumber()
		var root any
		if decoder.Decode(&root) != nil {
			return false
		}
		if err := decoder.Decode(new(any)); err != io.EOF {
			return false
		}
		actual, exists = jsonPathValue(root, assertion.Path)
	case "header":
		var values []string
		for name, headerValues := range headers {
			if strings.EqualFold(name, assertion.Path) {
				values = append(values, headerValues...)
			}
		}
		exists = len(values) > 0
		if exists {
			actual = strings.Join(values, ", ")
		}
	default:
		return false
	}

	if assertion.Operator == "exists" {
		return exists
	}
	if assertion.Operator == "not_exists" {
		return !exists
	}
	if !exists || assertion.Value == nil {
		return false
	}

	var expected string
	if bytes.Equal(bytes.TrimSpace(assertion.Value), []byte("null")) {
		expected = "null"
	} else if err := json.Unmarshal(assertion.Value, &expected); err != nil {
		return false
	}
	actualText, ok := assertionText(actual)
	if !ok {
		return false
	}

	switch assertion.Operator {
	case "equals":
		return actualText == expected
	case "not_equals":
		return actualText != expected
	case "contains":
		switch value := actual.(type) {
		case string:
			return strings.Contains(value, expected)
		case []any:
			for _, item := range value {
				itemText, valid := assertionText(item)
				if valid && itemText == expected {
					return true
				}
			}
		}
	case "greater_than", "less_than":
		actualNumber, actualOK := parseAssertionNumber(actualText)
		expectedNumber, expectedOK := parseAssertionNumber(expected)
		if !actualOK || !expectedOK {
			return false
		}
		if assertion.Operator == "greater_than" {
			return actualNumber.Cmp(expectedNumber) > 0
		}
		return actualNumber.Cmp(expectedNumber) < 0
	}
	return false
}

func parseAssertionNumber(value string) (*big.Rat, bool) {
	if len(value) == 0 || len(value) > 1024 || !json.Valid([]byte(value)) {
		return nil, false
	}
	if exponentIndex := strings.IndexAny(value, "eE"); exponentIndex >= 0 {
		exponent, err := strconv.Atoi(value[exponentIndex+1:])
		if err != nil || exponent < -10000 || exponent > 10000 {
			return nil, false
		}
	}
	number, ok := new(big.Rat).SetString(value)
	return number, ok
}

func jsonPathValue(root any, path string) (any, bool) {
	current := root
	if path == "" {
		return current, true
	}
	for _, segment := range strings.Split(path, ".") {
		switch value := current.(type) {
		case map[string]any:
			current, _ = value[segment]
			if _, ok := value[segment]; !ok {
				return nil, false
			}
		case []any:
			index, err := strconv.Atoi(segment)
			if err != nil || index < 0 || index >= len(value) {
				return nil, false
			}
			current = value[index]
		default:
			return nil, false
		}
	}
	return current, true
}

func assertionText(value any) (string, bool) {
	switch value := value.(type) {
	case string:
		return value, true
	case json.Number:
		return value.String(), true
	case bool:
		return strconv.FormatBool(value), true
	case nil:
		return "null", true
	default:
		encoded, err := json.Marshal(value)
		return string(encoded), err == nil
	}
}
