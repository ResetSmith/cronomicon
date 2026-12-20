package api

// AfterKeyLabelRead sets the seam a key's edit calls between reading the
// key's label and its transaction, for one call, and returns the restore.
func AfterKeyLabelRead(f func()) (restore func()) {
	orig := keyLabelRead
	keyLabelRead = func() {
		keyLabelRead = orig
		f()
	}
	return func() { keyLabelRead = orig }
}
