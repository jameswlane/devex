//go:build !unix

package sdk

func chownTransportFiles(_ *OperationPrivilege, _ ...string) error {
	return nil
}
