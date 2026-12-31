//go:build !unix && !windows

package settings

func lockStateDir(string) (func(), error) {
	return func() {}, nil
}
