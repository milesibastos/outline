package repo

import "github.com/pocketbase/pocketbase/core"

// App returns the app the store reads and writes through.
func (s *Store) App() core.App { return s.app }
