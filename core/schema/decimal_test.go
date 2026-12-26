package schema

import "testing"

func decimalCode(t *testing.T, f Field, value string) string {
	t.Helper()
	err := Validate(f, value)
	if err == nil {
		return ""
	}
	return AsViolation(err).Code()
}

func TestDecimalExponentPastPostgresRangeRefused(t *testing.T) {
	for _, f := range []Field{
		{Name: "amount", Type: Decimal},
		{Name: "amount", Type: Decimal, RawType: "NUMERIC"},
		{Name: "amount", Type: Decimal, RawType: "TEXT"},
	} {
		for _, s := range []string{"1e-1001", "1e1001", "0e-1001", "-1E+1001", ".5e-1001", "1e-999999", "1e-999999999", "1e-99999999999999999999"} {
			if got := decimalCode(t, f, s); got != "decimal_exponent" {
				t.Errorf("RawType %q: %q = %q, want decimal_exponent", f.RawType, s, got)
			}
		}
	}
	open := Field{Name: "amount", Type: Decimal, RawType: "NUMERIC"}
	for _, s := range []string{"1e-1000", "1e-0001000", "1e300"} {
		if got := decimalCode(t, open, s); got != "" {
			t.Errorf("NUMERIC %q = %q", s, got)
		}
	}
}

func TestDecimalIntegerDigitsPastColumnRefused(t *testing.T) {
	f := Field{Name: "amount", Type: Decimal}
	for _, s := range []string{"1e16", "1e15", "12345678901234567", "1000000000000000", "-1000000000000000", "0.0000000001e25", "1000000000000000.0000"} {
		if got := decimalCode(t, f, s); got != "decimal_integer_digits" {
			t.Errorf("%q = %q, want decimal_integer_digits", s, got)
		}
	}
	for _, s := range []string{"999999999999999", "999999999999999.9999", "-999999999999999.9999", "1e14", "000000000000000000001", "0", "-0", "0.0", "+12.5"} {
		if got := decimalCode(t, f, s); got != "" {
			t.Errorf("%q = %q", s, got)
		}
	}
}

func TestDecimalFractionDigitsPastColumnRefused(t *testing.T) {
	f := Field{Name: "amount", Type: Decimal}
	for _, s := range []string{"1.23456", "0.00001", "1e-5", "1.5e-4", "-0.12345", "12345.678901"} {
		if got := decimalCode(t, f, s); got != "decimal_fraction_digits" {
			t.Errorf("%q = %q, want decimal_fraction_digits", s, got)
		}
	}
	for _, s := range []string{"1.2345", "1.23450000", "12345e-4", "0.0001", "1e-4", "00001.1000", "5."} {
		if got := decimalCode(t, f, s); got != "" {
			t.Errorf("%q = %q", s, got)
		}
	}
}

func TestDecimalRawTypePrecisionIsTheColumn(t *testing.T) {
	for _, c := range []struct{ raw, value, want string }{
		{"NUMERIC(10,2)", "12345678.12", ""},
		{"NUMERIC(10,2)", "123456789.1", "decimal_integer_digits"},
		{"NUMERIC(10,2)", "1.123", "decimal_fraction_digits"},
		{"numeric( 5 )", "12345", ""},
		{"numeric( 5 )", "123456", "decimal_integer_digits"},
		{"numeric( 5 )", "1.5", "decimal_fraction_digits"},
		{"decimal(30, 10)", "12345678901234567890.1234567891", ""},
		{"decimal(30, 10)", "1.12345678901", "decimal_fraction_digits"},
		{"DECIMAL(4,4)", "0.1234", ""},
		{"DECIMAL(4,4)", "1", "decimal_integer_digits"},
		{"NUMERIC", "1.123456789012345678901234567890", ""},
		{"NUMERIC", "1e300", ""},
		{"TEXT", "1.123456789", ""},
	} {
		if got := decimalCode(t, Field{Name: "amount", Type: Decimal, RawType: c.raw}, c.value); got != c.want {
			t.Errorf("RawType %q %q = %q, want %q", c.raw, c.value, got, c.want)
		}
	}
}

func TestDecimalColumnViolationParams(t *testing.T) {
	f := Field{Name: "amount", Type: Decimal}
	if v := AsViolation(Validate(f, "1.23456")); v.Params["max"] != 4 {
		t.Errorf("fraction params = %v", v.Params)
	}
	if v := AsViolation(Validate(f, "1e16")); v.Params["max"] != 15 {
		t.Errorf("integer params = %v", v.Params)
	}
	if v := AsViolation(Validate(f, "1e-1001")); v.Params["max"] != MaxDecimalExponent {
		t.Errorf("exponent params = %v", v.Params)
	}
}

func TestDecimalColumn(t *testing.T) {
	for _, c := range []struct {
		raw     string
		p, s    int
		bounded bool
	}{
		{"", 19, 4, true}, {"NUMERIC(10,2)", 10, 2, true}, {" Decimal ( 8 ) ", 8, 0, true},
		{"NUMERIC", 0, 0, false}, {"NUMERIC(3,5)", 0, 0, false}, {"NUMERIC(0)", 0, 0, false},
		{"NUMERIC(1001)", 0, 0, false}, {"NUMERIC(10,-2)", 0, 0, false}, {"TEXT", 0, 0, false},
		{"NUMERIC(10,2) NOT NULL", 0, 0, false},
	} {
		if p, s, ok := DecimalColumn(Field{Type: Decimal, RawType: c.raw}); p != c.p || s != c.s || ok != c.bounded {
			t.Errorf("DecimalColumn(%q) = %d,%d,%v want %d,%d,%v", c.raw, p, s, ok, c.p, c.s, c.bounded)
		}
	}
}

func TestDecimalScaleReadsPastThePrecision(t *testing.T) {
	for raw, want := range map[string]int{
		"": 4, "NUMERIC(10,2)": 2, "NUMERIC(10)": 0, "NUMERIC(3,5)": 5,
		"NUMERIC": -1, "TEXT": -1, "NUMERIC(0,2)": -1, "NUMERIC(3,1001)": -1,
	} {
		if scale, ok := DecimalScale(Field{Type: Decimal, RawType: raw}); ok != (want >= 0) || scale != max(want, 0) {
			t.Errorf("DecimalScale(%q) = %d,%v want %d", raw, scale, ok, want)
		}
	}
}

func TestDecimalExactOnSQLite(t *testing.T) {
	for _, sample := range []struct {
		column, literal string
		want            bool
	}{
		{"", "123456789012345.1", false}, {"", "12345678901234.5", true}, {"", "999999999999999.1234", false},
		{"", "0.000000000000001234", true}, {"", "123456789012345", true}, {"NUMERIC(30,0)", "123456789012345678", true},
		{"NUMERIC(30,0)", "1234567890123456789", true}, {"NUMERIC(30,0)", "9223372036854775807", true},
		{"NUMERIC(30,0)", "-9223372036854775808", true}, {"NUMERIC(30,0)", "+9223372036854775807", true},
		{"NUMERIC(30,0)", "9223372036854775808", false}, {"NUMERIC(30,0)", "-9223372036854775809", false},
		{"NUMERIC(30,0)", "10000000000000000000", true}, {"NUMERIC(30,0)", "1234567890123456789.0", false},
		{"NUMERIC(30,0)", "123456789012345678.0", false}, {"NUMERIC(30,0)", "1e18", true},
		{"DECIMAL(19,0)", "999999999999999e3", false}, {"INTEGER", "-999999999999999000.0", false},
		{"DECIMAL(19,0)", "999999999999999000", true}, {"REAL", "999999999999999e3", true},
		{"REAL", "9223372036854775807", false}, {"REAL", "-9223372036854775808", false},
		{"REAL", "1234567890123456789", false}, {"float", "9007199254740993", false},
		{"DOUBLE PRECISION", "9007199254740993", false}, {"REAL", "123456789012345", true},
		{"REAL", "1e-400", false}, {"REAL", "0e-400", true}, {"FLOATING POINT", "9223372036854775807", true},
		{"REALINT", "9223372036854775807", true}, {"REAL TEXT", "9223372036854775807", true},
		{"BLOB REAL", "9223372036854775807", true}, {"", "-1.00000000000000", true}, {"", "1.2e-3", true},
		{"NUMERIC", "1e-400", false}, {"NUMERIC", "-1e-400", false}, {"NUMERIC", "1e-320", false},
		{"NUMERIC", "1e-307", true}, {"NUMERIC", "0e-400", true}, {"NUMERIC", "-0.0", true},
		{"NUMERIC", "0.0000000000000000001", true}, {"TEXT", "1e-400", true}, {"TEXT", "999999999999999.1234", true},
		{"varchar(40)", "999999999999999.1234", true}, {"BLOB", "999999999999999.1234", true},
		{"BIGINT", "999999999999999.1234", false}, {"POINT", "999999999999999.1234", false},
	} {
		if got := DecimalExactOnSQLite(sample.column, sample.literal); got != sample.want {
			t.Errorf("DecimalExactOnSQLite(%q, %q) = %v, want %v", sample.column, sample.literal, got, sample.want)
		}
	}
}

func TestSQLiteDecimalRefusalReason(t *testing.T) {
	for _, s := range []struct {
		literal, reason, param string
		value                  any
	}{
		{"9223372036854775808", ReasonDecimalSignificantDigits.Code(), "max", SQLiteDecimalDigits},
		{"1e-400", ReasonDecimalUnderflow.Code(), "min", "1e-307"},
		{"999999999999999e3", ReasonDecimalRounding.Code(), "", nil},
	} {
		if v, refused := SQLiteDecimalRefusal("NUMERIC", s.literal); !refused || v.Reason.Code() != s.reason || v.Params[s.param] != s.value {
			t.Errorf("SQLiteDecimalRefusal(%q) = %v %v %v", s.literal, refused, v.Reason.Code(), v.Params)
		}
	}
}

func TestDecimalExactOnSQLiteRealAffinity(t *testing.T) {
	for _, col := range []string{"REAL", "DOUBLE PRECISION", "FLOAT"} {
		if DecimalExactOnSQLite(col, "123456789012345678") {
			t.Errorf("%s accepted precision-losing int", col)
		}
	}
}

func TestDecimalExactOnSQLiteFloatRange(t *testing.T) {
	for _, value := range []string{"1e400", "1e-400"} {
		if DecimalExactOnSQLite("NUMERIC", value) {
			t.Errorf("NUMERIC accepted %s", value)
		}
	}
	if !DecimalExactOnSQLite("NUMERIC", "0e-400") {
		t.Error("NUMERIC rejected zero")
	}
}
