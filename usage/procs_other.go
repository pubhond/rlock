//go:build !darwin && !linux

package usage

func Processes() ([]Proc, error) {
	return PS()
}
