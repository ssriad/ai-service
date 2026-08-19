package openai

// Vendor names ARE allowed inside an adapter package.
type OpenAIClient struct{}
func NewOpenAIClient() *OpenAIClient { return &OpenAIClient{} }
