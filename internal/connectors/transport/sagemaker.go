package transport

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
)

const emptySHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

const sagemakerTokenLifetime = 15 * time.Minute

func sagemakerToken(ctx context.Context, creds aws.Credentials, region string, now time.Time) (string, error) {
	query := fmt.Sprintf("?Action=CallWithBearerToken&X-Amz-Expires=%d", int(sagemakerTokenLifetime/time.Second))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://sagemaker.amazonaws.com/"+query, nil)
	if err != nil {
		return "", err
	}
	// The presigned request has no body; botocore signs the empty body's hash.
	presigned, _, err := v4.NewSigner().PresignHTTP(ctx, creds, req, emptySHA256, "sagemaker", region, now)
	if err != nil {
		return "", err
	}
	return "sagemaker-api-key-" + base64.StdEncoding.EncodeToString([]byte(strings.TrimPrefix(presigned, "https://")+"&Version=1")), nil
}
