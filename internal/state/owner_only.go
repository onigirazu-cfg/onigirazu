package state

import "os"

// createOwnerOnly opens path for writing, empty and with mode 0600. The mode
// given to OpenFile applies only to a new file, so an existing one is changed
// first, and it is emptied only after that worked.
func createOwnerOnly(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE, 0600) // #nosec G304 -- paths come from the state configuration
	if err != nil {
		return nil, err
	}
	err = f.Chmod(0600)
	if err == nil {
		err = f.Truncate(0)
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

// writeOwnerOnly is os.WriteFile with mode 0600 also for an existing file.
func writeOwnerOnly(path string, data []byte) error {
	f, err := createOwnerOnly(path)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}
