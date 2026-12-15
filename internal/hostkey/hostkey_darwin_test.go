package hostkey

import "testing"

func TestParseHardwareHostKey(t *testing.T) {
	const output = `| {
    "IOPlatformSerialNumber" = "serial"
    "IOPlatformUUID" = "00000000-0000-0000-0000-000000000000"
  }`
	if got, ok := parseHardwareHostKey([]byte(output)); !ok || got != "mac-12b9377cbe7e" {
		t.Errorf("parseHardwareHostKey = %q, %t; want mac-12b9377cbe7e, true", got, ok)
	}
	for _, output := range []string{`"Model" = "MacBookPro"`, `"IOPlatformUUID" = "unterminated`, `"IOPlatformUUID" = ""`} {
		if got, ok := parseHardwareHostKey([]byte(output)); ok || got != "" {
			t.Errorf("parseHardwareHostKey(%q) = %q, %t; want no key", output, got, ok)
		}
	}
}
