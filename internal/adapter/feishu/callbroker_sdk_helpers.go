package feishu

import (
	"fmt"
	"reflect"
	"strings"

	larkcore "github.com/larksuite/oapi-sdk-go/v3/core"
)

type sdkCheckedResp interface {
	comparable
	Success() bool
}

// checkSDKResp translates nil or non-success Feishu SDK responses into an
// *APIError inside a DoSDK callback so permission cooldowns and rate-limit
// retries observe platform metadata while preserving non-nil responses.
func checkSDKResp[T sdkCheckedResp](api string, resp T, err error) (T, error) {
	if err != nil {
		return resp, err
	}
	var zero T
	if resp == zero {
		return zero, fmt.Errorf("%s returned nil response", strings.TrimSpace(api))
	}
	if !resp.Success() {
		apiResp, codeErr := extractSDKRespErrorMeta(resp)
		return resp, newAPIError(api, apiResp, codeErr)
	}
	return resp, nil
}

func extractSDKRespErrorMeta(resp any) (*larkcore.ApiResp, larkcore.CodeError) {
	var apiResp *larkcore.ApiResp
	var codeErr larkcore.CodeError
	rv := reflect.ValueOf(resp)
	if rv.Kind() != reflect.Ptr || rv.IsNil() {
		return nil, codeErr
	}
	elem := rv.Elem()
	if elem.Kind() != reflect.Struct {
		return nil, codeErr
	}
	if f := elem.FieldByName("ApiResp"); f.IsValid() && f.CanInterface() {
		if v, ok := f.Interface().(*larkcore.ApiResp); ok {
			apiResp = v
		}
	}
	if f := elem.FieldByName("CodeError"); f.IsValid() && f.CanInterface() {
		if v, ok := f.Interface().(larkcore.CodeError); ok {
			codeErr = v
		}
	}
	return apiResp, codeErr
}
