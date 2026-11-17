package v4l

import "testing"

// TestProbeAutoCompatible: the automatic-probe list is CLOSED — only the
// explicitly verified driver/device combination qualifies (D020: the
// D013/D014 result must not be generalized). Other uvcvideo devices, other
// drivers and missing QUERYCAP data are all rejected.
func TestProbeAutoCompatible(t *testing.T) {
	cases := []struct {
		name   string
		driver string
		card   string
		want   bool
	}{
		{"verified pw513", "uvcvideo", "PW513: PW513", true},
		{"case-insensitive", "UVCVIDEO", "AVerMedia PW513 Camera", true},
		{"same driver, different device", "uvcvideo", "Logitech Webcam C920", false},
		{"different driver", "uvcvideo1", "PW513", false},
		{"unknown driver", "v4l2loopback", "Dummy video device (PW513)", false},
		{"missing querycap", "", "", false},
		{"empty card", "uvcvideo", "", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ProbeAutoCompatible(tc.driver, tc.card); got != tc.want {
				t.Fatalf("ProbeAutoCompatible(%q, %q) = %v, want %v", tc.driver, tc.card, got, tc.want)
			}
		})
	}
}
