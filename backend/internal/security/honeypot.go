package security

func (s *Service) honeypotSnippet() string {
	s.hpMu.Lock()
	defer s.hpMu.Unlock()
	return s.hpSnippet
}

func (s *Service) HoneypotEnabled() bool {
	return s.honeypotSnippet() != ""
}

func (s *Service) applyPolicyOnly() error {
	_, err := s.applyPolicy()
	return err
}

func (s *Service) SetHoneypotSnippet(snippet string) error {
	s.hpMu.Lock()
	changed := s.hpSnippet != snippet
	s.hpSnippet = snippet
	s.hpMu.Unlock()
	if !changed {
		return nil
	}
	_, err := s.applyPolicy()
	return err
}
