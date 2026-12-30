package v1alpha1

import "strings"

// SplitNames returns the names in the value of an annotation such as ReplaceAnnotation.
func SplitNames(value string) []string {
	return strings.FieldsFunc(value, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	})
}

// Named reports whether name is that of the VM, now or before it got its address.
func (s *VMStatus) Named(name string) bool {
	return s.Name == name || s.InitialName != "" && s.InitialName == name
}
