package idemstore

import "time"

// RenewOn makes the runs of the store renew their lease when tick does.
func (s *Store) RenewOn(tick <-chan time.Time) {
	s.renewals = func() (<-chan time.Time, func()) { return tick, func() {} }
}
