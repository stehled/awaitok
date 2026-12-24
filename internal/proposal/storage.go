package proposal

import (
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
)

type storageStats struct {
	mu             sync.Mutex
	writing        int64
	minFree, quota int64
	uploadBytes    atomic.Int64
	downloadBytes  atomic.Int64
	writeErrors    atomic.Int64
	deleteFailures atomic.Int64
	refused        atomic.Int64
}

func (s *Store) hasSpace(floor, size int64) bool {
	free, err := s.blobs.AvailableBytes()
	if err != nil || free < floor || free-floor < size {
		s.storage.refused.Add(1)
		return false
	}
	return true
}

// Serialize admission, not streaming. Charge the full size of each concurrent
// PUT until its metadata commits, even if its reservation expires mid-write.
func (s *Store) startWrite(floor, size int64) bool {
	s.storage.mu.Lock()
	defer s.storage.mu.Unlock()
	if !s.hasSpace(floor, s.storage.writing+size) {
		return false
	}
	s.storage.writing += size
	return true
}
func (s *Store) finishWrite(size int64) {
	s.storage.mu.Lock()
	s.storage.writing -= size
	s.storage.mu.Unlock()
}

type downloadMeter struct {
	http.ResponseWriter
	stats *storageStats
	skip  bool
}

func (m *downloadMeter) WriteHeader(status int) {
	m.skip = status != http.StatusOK && status != http.StatusPartialContent
	m.ResponseWriter.WriteHeader(status)
}
func (m *downloadMeter) Write(p []byte) (int, error) {
	n, err := m.ResponseWriter.Write(p)
	if !m.skip {
		m.stats.downloadBytes.Add(int64(n))
	}
	return n, err
}

func (s *Store) storageCounters() string {
	var out string
	for _, m := range []struct {
		name  string
		value int64
	}{
		{"upload_bytes", s.storage.uploadBytes.Load()},
		{"download_bytes", s.storage.downloadBytes.Load()},
		{"write_errors", s.storage.writeErrors.Load()},
		{"delete_errors", s.storage.deleteFailures.Load()},
		{"space_refusals", s.storage.refused.Load()},
	} {
		out += fmt.Sprintf("# TYPE awaitok_files_%[1]s_total counter\nawaitok_files_%[1]s_total %[2]d\n", m.name, m.value)
	}
	return out
}
