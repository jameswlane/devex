package fs

import (
	"sync"

	"github.com/spf13/afero"
)

var (
	AppFs    = afero.NewOsFs()
	AppAfero = &afero.Afero{Fs: AppFs}
	initOnce sync.Once
)

func ensureInitialized() {
	initOnce.Do(func() {
		if AppFs == nil {
			AppFs = afero.NewOsFs()
			AppAfero = &afero.Afero{Fs: AppFs}
		}
	})
}

func UseMemMapFs() {
	SetFs(afero.NewMemMapFs())
}

func UseOsFs() {
	SetFs(afero.NewOsFs())
}

func SetFs(fs afero.Fs) {
	AppFs = fs
	AppAfero = &afero.Afero{Fs: fs}
}

func Exists(path string) (bool, error) {
	ensureInitialized()
	return AppAfero.Exists(path)
}
