package provider

import (
	"context"
	"fmt"
	"sync"

	"github.com/authika-io/authika-go"
)

const (
	testCredential = "east-admin:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	westCredential = "west-admin:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
)

func failure(code string) error { return &authika.AdminError{Code: code} }

// fake follows the administration example: versions guard changes and deleted
// IDs stay reserved.
type fake struct {
	mu     sync.Mutex
	rows   map[string]*authika.Record
	serial int
	// fail returns an error for an operation. When applied is true, the change
	// happens anyway and only the answer is lost.
	fail func(operation string) (err error, applied bool)
	log  []string
}

func newFake() *fake { return &fake{rows: map[string]*authika.Record{}} }

func (f *fake) next() string {
	f.serial++
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", f.serial)
}

func (f *fake) do(operation, id, version string, change func(row *authika.Record) *authika.Record) (authika.Record, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log = append(f.log, operation)
	var lost error
	if f.fail != nil {
		err, applied := f.fail(operation)
		if err != nil && !applied {
			return authika.Record{}, err
		}
		lost = err
	}
	row, known := f.rows[id]
	if operation == "create" {
		if known {
			return authika.Record{}, failure("conflict")
		}
		row = &authika.Record{Enabled: true}
	} else if row == nil {
		return authika.Record{}, failure("not_found")
	} else if operation != "read" && row.Version != version {
		return authika.Record{}, failure("conflict")
	}
	if operation != "read" {
		if row = change(row); row != nil {
			row.Version = f.next()
		}
		f.rows[id] = row
	}
	if lost != nil || row == nil {
		return authika.Record{}, lost
	}
	return *row, nil
}

func (f *fake) Read(_ context.Context, id string) (authika.Record, error) {
	return f.do("read", id, "", nil)
}

func (f *fake) Create(_ context.Context, id, label string) (authika.Record, error) {
	return f.do("create", id, "", func(r *authika.Record) *authika.Record { r.Label = label; return r })
}

func (f *fake) Update(_ context.Context, id, label, version string) (authika.Record, error) {
	return f.do("update", id, version, func(r *authika.Record) *authika.Record { r.Label = label; return r })
}

func (f *fake) Disable(_ context.Context, id, version string) (authika.Record, error) {
	return f.do("disable", id, version, func(r *authika.Record) *authika.Record { r.Enabled = false; return r })
}

func (f *fake) Enable(_ context.Context, id, version string) (authika.Record, error) {
	return f.do("enable", id, version, func(r *authika.Record) *authika.Record { r.Enabled = true; return r })
}

func (f *fake) Delete(_ context.Context, id, version string) error {
	_, err := f.do("delete", id, version, func(*authika.Record) *authika.Record { return nil })
	return err
}

// outside changes a record the way another administrator would.
func (f *fake) outside(id string, change func(*authika.Record)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f.rows[id])
	f.rows[id].Version = f.next()
}

func (f *fake) failing(operation string, err error, applied bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail = func(current string) (error, bool) {
		if current == operation {
			return err, applied
		}
		return nil, false
	}
}

func (f *fake) heal() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail = nil
}
