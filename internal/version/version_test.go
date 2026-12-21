package version

import "testing"

func TestString(t *testing.T) {
	tests := []struct {
		name, set, want string
	}{
		{"default", "dev", "dev"},
		{"empty falls back", "", "dev"},
		{"set at link time", "v1.2.3", "v1.2.3"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			old := Version
			t.Cleanup(func() { Version = old })
			Version = tt.set
			if got := String(); got != tt.want {
				t.Errorf("String() = %q, want %q", got, tt.want)
			}
		})
	}
}
