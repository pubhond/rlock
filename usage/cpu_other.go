//go:build !darwin

package usage

func SystemCPU() CPUReader {
	return ReadCPU(CPUFile)
}
