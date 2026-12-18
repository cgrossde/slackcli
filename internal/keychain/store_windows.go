//go:build windows

package keychain

import (
	"fmt"
	"syscall"
	"unsafe"
)

const (
	credTypeGeneric         = 1
	credPersistLocalMachine = 2
	credentialErrorNotFound = syscall.Errno(1168)
)

type credentialStore struct{}

type credentialAttribute struct {
	KeywordName *uint16
	Flags       uint32
	ValueSize   uint32
	Value       *byte
}

type credential struct {
	Flags              uint32
	Type               uint32
	TargetName         *uint16
	Comment            *uint16
	LastWritten        syscall.Filetime
	CredentialBlobSize uint32
	CredentialBlob     *byte
	Persist            uint32
	AttributeCount     uint32
	Attributes         *credentialAttribute
	TargetAlias        *uint16
	UserName           *uint16
}

var (
	advapi32    = syscall.NewLazyDLL("advapi32.dll")
	credWriteW  = advapi32.NewProc("CredWriteW")
	credReadW   = advapi32.NewProc("CredReadW")
	credDeleteW = advapi32.NewProc("CredDeleteW")
	credFree    = advapi32.NewProc("CredFree")
)

// platformStore: Windows has no Keychain, so every build uses Credential
// Manager. There is no binary-bound variant and nothing to migrate.
func platformStore() secretStore { return credentialStore{} }

func credentialTarget(account string) (*uint16, error) {
	return syscall.UTF16PtrFromString("slackcli:" + account)
}

func (credentialStore) get(account string) (string, error) {
	target, err := credentialTarget(account)
	if err != nil {
		return "", fmt.Errorf("invalid credential account %q: %w", account, err)
	}

	var result *credential
	ret, _, callErr := credReadW.Call(
		uintptr(unsafe.Pointer(target)),
		uintptr(credTypeGeneric),
		0,
		uintptr(unsafe.Pointer(&result)),
	)
	if ret == 0 {
		if callErr == credentialErrorNotFound {
			return "", ErrNotFound
		}
		return "", fmt.Errorf("CredReadW: %w", callErr)
	}
	if result == nil {
		return "", fmt.Errorf("CredReadW returned a nil credential")
	}
	defer credFree.Call(uintptr(unsafe.Pointer(result)))

	if result.CredentialBlobSize == 0 || result.CredentialBlob == nil {
		return "", nil
	}
	blob := unsafe.Slice(result.CredentialBlob, result.CredentialBlobSize)
	return string(blob), nil
}

func (credentialStore) set(account, secret string) error {
	if err := validateSecretSize(account, secret); err != nil {
		return err
	}
	target, err := credentialTarget(account)
	if err != nil {
		return fmt.Errorf("invalid credential account %q: %w", account, err)
	}
	username, err := syscall.UTF16PtrFromString(account)
	if err != nil {
		return fmt.Errorf("invalid credential account %q: %w", account, err)
	}

	blob := []byte(secret)
	var blobPtr *byte
	if len(blob) > 0 {
		blobPtr = &blob[0]
	}
	entry := credential{
		Type:               credTypeGeneric,
		TargetName:         target,
		CredentialBlobSize: uint32(len(blob)),
		CredentialBlob:     blobPtr,
		Persist:            credPersistLocalMachine,
		UserName:           username,
	}
	ret, _, callErr := credWriteW.Call(uintptr(unsafe.Pointer(&entry)), 0)
	if ret == 0 {
		return fmt.Errorf("CredWriteW: %w", callErr)
	}
	return nil
}

func (credentialStore) del(account string) error {
	target, err := credentialTarget(account)
	if err != nil {
		return fmt.Errorf("invalid credential account %q: %w", account, err)
	}
	ret, _, callErr := credDeleteW.Call(
		uintptr(unsafe.Pointer(target)),
		uintptr(credTypeGeneric),
		0,
	)
	if ret == 0 {
		if callErr == credentialErrorNotFound {
			return ErrNotFound
		}
		return fmt.Errorf("CredDeleteW: %w", callErr)
	}
	return nil
}
