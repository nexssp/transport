package thttp

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"reflect"
	"strings"

	"github.com/nexssp/flow/compiler/secret"
	"github.com/nexssp/kernel/action"
	"github.com/nexssp/kernel/xctx"
	"github.com/nexssp/kernel/xerr"

	"github.com/nexssp/transport"
	"github.com/nexssp/transport/codec"
)

type handlerMode uint8

const (
	modeTyped handlerMode = iota
	modeRaw
	modeStream
)

//nolint:gocyclo // HTTP handler branches mirror request lifecycle and preserve existing codec behavior.
func (t *Transport) httpHandler(ex action.Executable, meta *action.Meta, mode handlerMode, secretBinding ...*SecretHeaderBinding) http.HandlerFunc {
	var typedResponse bool
	if typed, ok := ex.(action.TypedPayload); ok {
		resType := typed.ResPayload()
		typedResponse = isTypedHTTPResponse(resType)
	}

	return func(writer http.ResponseWriter, request *http.Request) {
		var binding *SecretHeaderBinding
		if len(secretBinding) > 0 {
			binding = secretBinding[0]
		}
		ctx := request.Context()
		requestID := xctx.RequestIDFrom(ctx)
		if requestID == "" {
			requestID = request.Header.Get(transport.HeaderRequestID)
		}
		if requestID != "" {
			writer.Header().Set(transport.HeaderRequestID, requestID)
		}
		if binding != nil {
			values := request.Header.Values(binding.Header)
			if len(values) > 1 || len(values) == 1 && strings.TrimSpace(values[0]) == "" {
				writeActionError(writer, request, t.codec, xerr.BadRequest("invalid secret header"), requestID, http.StatusBadRequest, t.bodyLimitStatus)
				return
			}
		}
		if executionID := request.Header.Get(transport.HeaderExecutionID); executionID != "" {
			ctx = action.WithExecutionID(ctx, executionID)
			writer.Header().Set(transport.HeaderExecutionID, executionID)
		}
		traceID, spanID := request.Header.Get(transport.HeaderTraceID), request.Header.Get(transport.HeaderSpanID)
		if traceID != "" || spanID != "" {
			ctx = action.WithTraceContext(ctx, traceID, spanID)
		}
		request = request.WithContext(ctx)
		ctx = transport.WithHTTPExchange(ctx, request, writer)
		if mode == modeRaw {
			ctx = WithRawHTTPRequest(ctx, request.WithContext(ctx))
		}
		var streamWriter *httpStreamEventWriter
		if mode == modeStream {
			streamWriter = newHTTPStreamEventWriter(writer)
			ctx = WithStreamEventWriter(ctx, streamWriter)
		}

		result, err := ex.ExecuteDecoded(ctx, func(value any) error {
			if mode == modeRaw {
				return nil
			}
			decodeAndInject := func() error {
				if binding == nil {
					return nil
				}
				return injectSecretField(value, binding.Field, request.Header.Get(binding.Header))
			}
			if request.Method == http.MethodGet || request.Method == http.MethodHead || request.Method == http.MethodOptions {
				if err := BindFromTags(value, request); err != nil {
					return err
				}
				if err := BindMapFromHTTPRequest(value, request); err != nil {
					return err
				}
				return decodeAndInject()
			}
			hasBody, bodyErr := requestHasBody(request)
			if bodyErr != nil {
				return bodyErr
			}
			if !hasBody {
				if err := BindFromTags(value, request); err != nil {
					return err
				}
				if err := BindMapFromHTTPRequest(value, request); err != nil {
					return err
				}
				return decodeAndInject()
			}
			request.Body = http.MaxBytesReader(writer, request.Body, t.maxBodyBytes)
			mediaType, err := requestMediaType(request)
			if err != nil {
				return err
			}
			isFormBody := mediaType == "application/x-www-form-urlencoded" || mediaType == "multipart/form-data"
			if isFormBody {
				if err := decodeRequestWithMediaType(request, value, t.codec, t.maxBodyBytes, mediaType); err != nil {
					return err
				}
			} else if err := BindFromTags(value, request); err != nil {
				return err
			}
			if err := BindMapFromHTTPRequest(value, request); err != nil {
				return err
			}
			if decoder, ok := value.(HTTPDecoder); ok {
				if err := decoder.FromHTTPRequest(request); err != nil {
					return err
				}
				return decodeAndInject()
			}
			if isFormBody {
				return decodeAndInject()
			}
			if err := decodeRequestWithMediaType(request, value, t.codec, t.maxBodyBytes, mediaType); err != nil {
				return err
			}
			return decodeAndInject()
		})
		if err != nil {
			if mode == modeStream {
				publicErr := xerr.From(err).Public(requestID)
				if writeErr := streamWriter.WriteEvent(ctx, StreamEvent{Type: "error", Error: publicErr}); writeErr != nil {
					slog.DebugContext(ctx, "thttp: stream error event could not be written", "error", writeErr, "action", actionName(meta), "request_id", requestID)
				}
				return
			}
			if mode == modeRaw {
				slog.ErrorContext(ctx, "thttp: raw HTTP action failed", "error", err, "action", actionName(meta), "request_id", requestID)
				http.Error(writer, "internal server error", http.StatusInternalServerError)
				return
			}
			if unsupported, ok := errors.AsType[*unsupportedContentTypeError](err); ok {
				err = &xerr.AppError{Kind: xerr.KindUnsupportedMediaType, Message: unsupported.Error()}
			}
			writeActionError(writer, request, t.codec, err, requestID, 0, t.bodyLimitStatus)
			return
		}

		if mode == modeRaw {
			tracked := &trackedResponseWriter{ResponseWriter: writer}
			writeRawHTTPResponse(ctx, tracked, result, actionName(meta))
			return
		}
		if mode == modeStream {
			if writeErr := streamWriter.WriteEvent(ctx, StreamEvent{Type: "done", Result: result}); writeErr != nil {
				slog.DebugContext(ctx, "thttp: stream completion event could not be written", "error", writeErr, "action", actionName(meta), "request_id", requestID)
			}
			return
		}

		if typedResponse {
			fallback := http.StatusOK
			if meta != nil && meta.SuccessStatus != 0 {
				fallback = meta.SuccessStatus
			}
			tracked := &trackedResponseWriter{ResponseWriter: writer}
			if err := writeTypedHTTPResponse(tracked, result, fallback, request.Method); err != nil {
				slog.ErrorContext(ctx, "thttp: write typed HTTP response", "error", err, "action", actionName(meta), "request_id", requestID)
				if !tracked.committed {
					http.Error(writer, "internal server error", http.StatusInternalServerError)
					return
				}
			}
			return
		}

		writer.Header().Set("Content-Type", t.codec.ContentType())
		status := http.StatusOK
		if meta != nil && meta.SuccessStatus != 0 {
			status = meta.SuccessStatus
		}
		writer.WriteHeader(status)
		if encodeErr := t.codec.NewEncoder(writer).Encode(result); encodeErr != nil {
			slog.ErrorContext(ctx, "thttp: write HTTP response", "error", encodeErr, "action", actionName(meta), "request_id", requestID)
		}
	}
}

func writeRawHTTPResponse(ctx context.Context, writer http.ResponseWriter, result any, name string) {
	var response RawHTTPResponse
	switch value := result.(type) {
	case RawHTTPResponse:
		response = value
	case *RawHTTPResponse:
		if value == nil {
			err := errors.New("raw action returned a nil *RawHTTPResponse")
			slog.ErrorContext(ctx, "thttp: invalid raw HTTP response", "error", err, "action", name)
			http.Error(writer, "internal server error", http.StatusInternalServerError)
			return
		}
		response = *value
	default:
		slog.ErrorContext(ctx, "thttp: invalid raw HTTP response type", "type", reflect.TypeOf(result), "action", name)
		http.Error(writer, "internal server error", http.StatusInternalServerError)
		return
	}
	if err := response.validate(); err != nil {
		slog.ErrorContext(ctx, "thttp: invalid raw HTTP response", "error", err, "action", name)
		if tracked, ok := writer.(*trackedResponseWriter); !ok || !tracked.committed {
			http.Error(writer, "internal server error", http.StatusInternalServerError)
		}
		return
	}
	if err := response.WriteTo(writer); err != nil {
		slog.ErrorContext(ctx, "thttp: write raw HTTP response", "error", err, "action", name)
	}
}

func writeActionError(writer http.ResponseWriter, request *http.Request, responseCodec codec.Codec, err error, requestID string, statusOverride, bodyLimitStatus int) {
	if responseCodec == nil {
		responseCodec = codec.Default
	}
	appErr := xerr.From(err)
	status := transport.MapToHTTPStatus(appErr.Kind)
	if maxBytesErr, ok := errors.AsType[*http.MaxBytesError](err); ok && maxBytesErr != nil {
		status = bodyLimitStatus
	}
	if statusOverride != 0 {
		status = statusOverride
	}
	writer.Header().Set("Content-Type", responseCodec.ContentType())
	writer.WriteHeader(status)
	if encodeErr := responseCodec.NewEncoder(writer).Encode(appErr.Public(requestID)); encodeErr != nil {
		slog.ErrorContext(request.Context(), "thttp: write HTTP error response", "error", encodeErr, "request_id", requestID)
	}
}

func actionName(meta *action.Meta) string {
	if meta == nil {
		return ""
	}
	return meta.Name
}

type trackedResponseWriter struct {
	http.ResponseWriter
	committed bool
}

func (writer *trackedResponseWriter) WriteHeader(status int) {
	writer.committed = true
	writer.ResponseWriter.WriteHeader(status)
}

func (writer *trackedResponseWriter) Write(body []byte) (int, error) {
	writer.committed = true
	return writer.ResponseWriter.Write(body)
}

//nolint:gocyclo // Reflection validation is deliberately explicit to keep writes safe.
func injectSecretField(target any, field, value string) error {
	if field == "" {
		return nil
	}
	rv := reflect.ValueOf(target)
	if !rv.IsValid() || rv.Kind() != reflect.Pointer || rv.IsNil() {
		return errors.New("thttp: secret header target is not writable")
	}
	rv = rv.Elem()
	dynamicRequest := rv.Kind() == reflect.Interface
	if rv.Kind() == reflect.Interface {
		if rv.IsNil() {
			rv.Set(reflect.ValueOf(make(map[string]any)))
		}
		rv = rv.Elem()
	}
	secretValue := reflect.ValueOf(secret.New(value))
	switch rv.Kind() {
	case reflect.Map:
		if rv.Type().Key().Kind() != reflect.String || !secretValue.Type().AssignableTo(rv.Type().Elem()) {
			return errors.New("thttp: secret header target map has an incompatible value type")
		}
		if rv.IsNil() {
			rv.Set(reflect.MakeMap(rv.Type()))
		}
		rv.SetMapIndex(reflect.ValueOf(field).Convert(rv.Type().Key()), secretValue)
		return nil
	case reflect.Struct:
		normalize := func(name string) string {
			return strings.ToLower(strings.NewReplacer("_", "", "-", "").Replace(name))
		}
		for i := range rv.NumField() {
			fieldType := rv.Type().Field(i)
			if fieldType.PkgPath != "" {
				continue
			}
			jsonTag := fieldType.Tag.Get("json")
			jsonName, _, _ := strings.Cut(jsonTag, ",")
			var match bool
			switch {
			case jsonTag == "-" || jsonName == "":
				match = normalize(fieldType.Name) == normalize(field)
			default:
				match = jsonName == field
			}
			if !match {
				continue
			}
			fieldValue := rv.Field(i)
			if !fieldValue.CanSet() {
				break
			}
			if secretValue.Type().AssignableTo(fieldValue.Type()) {
				fieldValue.Set(secretValue)
				return nil
			}
			if fieldValue.Kind() == reflect.Pointer && secretValue.Type().AssignableTo(fieldValue.Type().Elem()) {
				pointer := reflect.New(fieldValue.Type().Elem())
				pointer.Elem().Set(secretValue)
				fieldValue.Set(pointer)
				return nil
			}
			return errors.New("thttp: secret header target field has an incompatible type")
		}
		return errors.New("thttp: secret header target field is unavailable")
	case reflect.Interface, reflect.Pointer, reflect.Slice, reflect.String, reflect.UnsafePointer,
		reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64, reflect.Complex64, reflect.Complex128, reflect.Array,
		reflect.Chan, reflect.Func, reflect.Invalid:
		if dynamicRequest {
			return xerr.BadRequest("secret header requires an object request")
		}
		return errors.New("thttp: secret header target has an unsupported type")
	default:
		return errors.New("thttp: secret header target has an unsupported type")
	}
}
