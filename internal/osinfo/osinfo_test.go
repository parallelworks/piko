package osinfo

import "testing"

func TestParseLinuxOSRelease(t *testing.T) {
	cases := []struct {
		name string
		data string
		want string
	}{
		{
			name: "prefers PRETTY_NAME",
			data: "NAME=\"Ubuntu\"\nVERSION_ID=\"22.04\"\nPRETTY_NAME=\"Ubuntu 22.04.3 LTS\"\n",
			want: "Ubuntu 22.04.3 LTS",
		},
		{
			name: "falls back to NAME and VERSION_ID",
			data: "NAME=\"Red Hat Enterprise Linux\"\nVERSION_ID=\"8.1\"\n",
			want: "Red Hat Enterprise Linux 8.1",
		},
		{
			name: "NAME only when no version",
			data: "NAME=\"Alpine Linux\"\n",
			want: "Alpine Linux",
		},
		{
			name: "empty when nothing usable",
			data: "ID=weird\n",
			want: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseLinuxOSRelease(tc.data); got != tc.want {
				t.Errorf("parseLinuxOSRelease() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestFormatWindowsRelease(t *testing.T) {
	cases := []struct {
		name           string
		productName    string
		displayVersion string
		currentBuild   int
		want           string
	}{
		{
			name:           "server product name and version",
			productName:    "Windows Server 2022 Datacenter",
			displayVersion: "21H2",
			currentBuild:   20348,
			want:           "Windows Server 2022 Datacenter 21H2",
		},
		{
			name:         "product name only when no display version",
			productName:  "Windows Server 2019 Standard",
			currentBuild: 17763,
			want:         "Windows Server 2019 Standard",
		},
		{
			name:           "relabels Windows 11 builds that report as 10",
			productName:    "Windows 10 Pro",
			displayVersion: "23H2",
			currentBuild:   22631,
			want:           "Windows 11 Pro 23H2",
		},
		{
			name:           "leaves genuine Windows 10 alone",
			productName:    "Windows 10 Pro",
			displayVersion: "22H2",
			currentBuild:   19045,
			want:           "Windows 10 Pro 22H2",
		},
		{
			name:        "empty when product name is missing",
			productName: "  ",
			want:        "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := formatWindowsRelease(tc.productName, tc.displayVersion, tc.currentBuild); got != tc.want {
				t.Errorf("formatWindowsRelease() = %q, want %q", got, tc.want)
			}
		})
	}
}
