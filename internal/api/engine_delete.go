package api

// Delete marks tuple deleted in slotted page, removes index entry, and logs tombstone.
func (e *Engine) Delete(key uint64) error {
	if e.IsReadOnly() {
		return ErrReadOnlyReplica
	}
	return e.commit(func() error { return e.stageDelete(key) })
}
