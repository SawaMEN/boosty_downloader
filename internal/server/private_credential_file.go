package server

import (
	"errors"
	"io"
)

// The data directory is private and locked against cooperating writers.
// Pin each component, reject special/public files and bound allocation
// before decoding private authentication material.
func readPrivateCredentialFile(root, name string, limit int64) ([]byte, error) {
	file, err := openArchiveRegular(root, name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || info.Mode().Perm()&0077 != 0 || info.Size() <= 0 || info.Size() > limit {
		return nil, errors.New("небезопасный размер или права файла учётных данных")
	}
	raw, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) != info.Size() || int64(len(raw)) > limit {
		return nil, errors.New("файл учётных данных изменился при чтении")
	}
	return raw, nil
}
