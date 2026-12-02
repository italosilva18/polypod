package ai

import (
	"context"
	"os"
	"strings"

	"github.com/costa/polypod/internal/memory"
)

// ownerMemoryContext marks only trusted local or owner turns as able to read
// explicit global facts. Remote channel and user IDs alone are insufficient;
// the WhatsApp owner also needs a validated inbound gateway context.
// For isolated headless gateway runs (e.g. authenticated admin sessions), the
// host may pass POLYPOD_MEMORY_OWNER="owner:<hash>" to scope explicit and
// quote-verified dream memories to that single operator across chats without
// granting global cross-operator access.
func (s *Service) ownerMemoryContext(ctx context.Context, req AnswerRequest) context.Context {
	s.experienceMu.RLock()
	ownerChat := s.experienceOwnerChat
	s.experienceMu.RUnlock()
	if ownerExperienceTurn(ctx, req, ownerChat) {
		ctx = memory.WithGlobalMemoryAccess(ctx)
		return memory.WithOwnerLinkedMemory(ctx, req.Channel, ownerChat)
	}
	if req.Channel == "headless" && !strings.HasPrefix(req.UserID, "rotina_") {
		if owner := strings.TrimSpace(os.Getenv("POLYPOD_MEMORY_OWNER")); owner != "" {
			return memory.WithOwnerScope(ctx, owner)
		}
	}
	return ctx
}
