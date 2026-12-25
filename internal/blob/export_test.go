package blob

// ObjectPaths returns the content and sidecar paths of the object behind ref.
func (f *FS) ObjectPaths(ref string) (content, sidecar string, err error) {
	name, err := refName(ref)
	if err != nil {
		return "", "", err
	}
	content, sidecar = f.paths(name)
	return content, sidecar, nil
}

// EncodeRef exposes the ref format to tests.
var EncodeRef = encodeRef
