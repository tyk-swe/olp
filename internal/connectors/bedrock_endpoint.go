package connectors

import (
	"errors"
	"strings"
)

type Endpoints struct {
	Bedrock func(region string, discovery bool) (string, error)
}

func (e Endpoints) bedrock(region string, discovery bool) (string, error) {
	if e.Bedrock == nil {
		return "", errors.New("Bedrock endpoint resolution unavailable")
	}
	return e.Bedrock(region, discovery)
}

func (e Endpoints) bedrockAgentRuntime(region, base string) (string, error) {
	runtime, err := e.bedrock(region, false)
	if err != nil || base != runtime {
		return "", errors.New("Bedrock rerank needs the region's default Bedrock Runtime endpoint")
	}
	return bedrockAgentRuntimeOrigin(runtime) + "/rerank", nil
}

func bedrockAgentRuntimeOrigin(runtime string) string {
	return strings.Replace(runtime, "://bedrock-runtime.", "://bedrock-agent-runtime.", 1)
}

func (c Config) BedrockModelARN(model string) string {
	if strings.HasPrefix(model, "arn:") {
		return model
	}
	partition := "aws"
	switch {
	case strings.HasPrefix(c.CloudRegion, "cn-"):
		partition = "aws-cn"
	case strings.HasPrefix(c.CloudRegion, "us-gov-"):
		partition = "aws-us-gov"
	}
	return "arn:" + partition + ":bedrock:" + c.CloudRegion + "::foundation-model/" + model
}

func (c Config) ValidateBedrockDuplex() error {
	if err := c.ValidateProfile(); err != nil {
		return err
	}
	if c.Hosting() != "bedrock-nova-sonic" {
		return errors.New("provider profile does not support Bedrock bidirectional streaming")
	}
	if !cloudIdentifier.MatchString(c.CloudRegion) {
		return errors.New("Bedrock bidirectional streaming requires an AWS region")
	}
	return nil
}

func (e Endpoints) BedrockDuplexEndpoint(c Config) (string, error) {
	if err := c.ValidateBedrockDuplex(); err != nil {
		return "", err
	}
	if c.Endpoint != "" {
		return c.Endpoint, nil
	}
	return e.bedrock(c.CloudRegion, false)
}
