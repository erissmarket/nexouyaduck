package initialize

import (
	"nexouyaduck/httpclient"
	"nexouyaduck/httpclient/bogdanfinn"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

const duckDuckGoModelsURL = "https://duck.ai/duckchat/v1/models"

type duckDuckGoModel struct {
	ID       string `json:"id"`
	Provider string `json:"provider"`
}

type duckDuckGoModelsResponse struct {
	Models []duckDuckGoModel `json:"models"`
}

type openAIModel struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	Created int64  `json:"created"`
	OwnedBy string `json:"owned_by"`
}

type openAIModelsResponse struct {
	Object string        `json:"object"`
	Data   []openAIModel `json:"data"`
}

// Verified free models on duck.ai
var fallbackLiveModels = []duckDuckGoModel{
	{ID: "gpt-6-luna", Provider: "openai"},
	{ID: "gpt-5.4-mini", Provider: "openai"},
	{ID: "claude-haiku-4-5", Provider: "anthropic"},
	{ID: "mistral-small-2603", Provider: "mistral"},
	{ID: "tinfoil/gpt-oss-120b", Provider: "tinfoil"},
	{ID: "tinfoil/gemma4-31b", Provider: "tinfoil"},
}

func defaultOpenAIModels(created int64) openAIModelsResponse {
	res := openAIModelsResponse{
		Object: "list",
		Data:   make([]openAIModel, 0, len(fallbackLiveModels)),
	}
	for _, m := range fallbackLiveModels {
		res.Data = append(res.Data, openAIModel{
			ID:      m.ID,
			Object:  "model",
			Created: created,
			OwnedBy: m.Provider,
		})
	}
	return res
}

func fetchDuckDuckGoModels(proxyURL string) (openAIModelsResponse, int, error) {
	now := time.Now().Unix()
	id := bogdanfinn.RandomBrowserIdentity()
	client := bogdanfinn.NewStdClientWithIdentityAndProxy(id, proxyURL)

	headers := make(httpclient.AuroraHeaders)
	headers.Set("accept", "application/json")
	headers.Set("origin", "https://duck.ai")
	headers.Set("referer", "https://duck.ai/")
	headers.Set("user-agent", id.UserAgent)

	response, err := client.Request(httpclient.GET, duckDuckGoModelsURL, headers, nil, nil)
	if err != nil {
		return defaultOpenAIModels(now), http.StatusOK, nil
	}
	defer response.Body.Close()

	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return defaultOpenAIModels(now), http.StatusOK, nil
	}

	models, err := parseDuckDuckGoModels(body, now)
	if err != nil || len(models.Data) == 0 {
		return defaultOpenAIModels(now), http.StatusOK, nil
	}
	return models, http.StatusOK, nil
}

func parseDuckDuckGoModels(body []byte, created int64) (openAIModelsResponse, error) {
	var upstream duckDuckGoModelsResponse
	if err := json.Unmarshal(body, &upstream); err != nil {
		return openAIModelsResponse{}, fmt.Errorf("decode DuckDuckGo models response: %w", err)
	}

	result := openAIModelsResponse{
		Object: "list",
		Data:   make([]openAIModel, 0, len(upstream.Models)),
	}
	for _, model := range upstream.Models {
		if model.ID == "" {
			continue
		}
		result.Data = append(result.Data, openAIModel{
			ID:      model.ID,
			Object:  "model",
			Created: created,
			OwnedBy: model.Provider,
		})
	}
	return result, nil
}
