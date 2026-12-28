package a

// A test may drop the refusal: quiet.
func subscribeInTest(m *Manager) {
	ch, cancel, _ := m.subscribeImpl("s")
	cancel()
	<-ch
}
