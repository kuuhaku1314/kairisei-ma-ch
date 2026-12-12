package httpapi

import (
	"encoding/json"
	"net/http"

	"kairisei.local/server/internal/game"
)

// Explore and story retries replay the committed grants. Both clients apply
// the user field to live account state, which may have changed since then.
func (a *API) writeCachedRewardResult(w http.ResponseWriter, cached json.RawMessage) {
	var result map[string]json.RawMessage
	if err := json.Unmarshal(cached, &result); err != nil || result == nil {
		writeError(w, http.StatusInternalServerError, "decode saved reward result")
		return
	}
	user, err := json.Marshal(a.userPayload())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "encode current user")
		return
	}
	result["user"] = user
	a.writeProtocol(w, result)
}

func battleAwardsInPresentBox(awards []game.TeamBattleFameAward) int {
	for _, award := range awards {
		if award.Result.InPresentBox {
			return 1
		}
	}
	return 0
}
