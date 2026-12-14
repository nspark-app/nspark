package market

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// 同时支持直接注入 Client 和标准 HTTP 客户端的重定向测试，不访问真实网络。
type marketIconRoundTripFunc func(*http.Request) (*http.Response, error)

func (roundTrip marketIconRoundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return roundTrip(request)
}

func (roundTrip marketIconRoundTripFunc) Do(request *http.Request) (*http.Response, error) {
	return roundTrip(request)
}

func marketIconImageData(t *testing.T, format string, width, height int) []byte {
	t.Helper()
	canvas := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			canvas.SetRGBA(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 0x7f, A: 0xff})
		}
	}
	var encoded bytes.Buffer
	var err error
	switch format {
	case "png":
		err = png.Encode(&encoded, canvas)
	case "jpeg":
		err = jpeg.Encode(&encoded, canvas, &jpeg.Options{Quality: 80})
	case "gif":
		err = gif.Encode(&encoded, canvas, nil)
	default:
		t.Fatalf("unexpected image format %q", format)
	}
	if err != nil {
		t.Fatal(err)
	}
	return encoded.Bytes()
}

func marketIconResponse(status int, body io.ReadCloser, contentLength int64) *http.Response {
	return &http.Response{
		StatusCode:    status,
		Header:        make(http.Header),
		Body:          body,
		ContentLength: contentLength,
	}
}

func marketIconDecodeDataURI(t *testing.T, uri string) image.Image {
	t.Helper()
	const prefix = "data:image/png;base64,"
	if !strings.HasPrefix(uri, prefix) {
		t.Fatalf("image data URI must start with %q", prefix)
	}
	data, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(uri, prefix))
	if err != nil {
		t.Fatalf("decode image data URI: %v", err)
	}
	decoded, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("decode normalized PNG: %v", err)
	}
	return decoded
}

// 记录实际读取字节与关闭次数，确认不依赖 Content-Length 且所有响应体都被关闭。
type marketIconTestBody struct {
	reader io.Reader
	bytes  int
	closes int
}

func (body *marketIconTestBody) Read(data []byte) (int, error) {
	n, err := body.reader.Read(data)
	body.bytes += n
	return n, err
}

func (body *marketIconTestBody) Close() error {
	body.closes++
	return nil
}

func TestClientLoadIconNormalizesPNGAndJPEG(t *testing.T) {
	for _, tc := range []struct {
		name          string
		format        string
		width, height int
		wantWidth     int
		wantHeight    int
	}{
		{name: "PNG aspect ratio", format: "png", width: 300, height: 100, wantWidth: 128, wantHeight: 43},
		{name: "JPEG aspect ratio", format: "jpeg", width: 100, height: 300, wantWidth: 43, wantHeight: 128},
		{name: "small PNG keeps dimensions", format: "png", width: 37, height: 19, wantWidth: 37, wantHeight: 19},
		{name: "small JPEG keeps dimensions", format: "jpeg", width: 19, height: 37, wantWidth: 19, wantHeight: 37},
		{name: "128px boundary", format: "png", width: 128, height: 64, wantWidth: 128, wantHeight: 64},
		{name: "side boundary", format: "png", width: 2048, height: 1, wantWidth: 128, wantHeight: 1},
		{name: "pixel boundary", format: "png", width: 2048, height: 512, wantWidth: 128, wantHeight: 32},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := marketIconImageData(t, tc.format, tc.width, tc.height)
			body := &marketIconTestBody{reader: bytes.NewReader(payload)}
			client := &Client{HTTPClient: marketIconRoundTripFunc(func(request *http.Request) (*http.Response, error) {
				if request.Method != http.MethodGet || request.Header.Get("Accept") != "image/png,image/jpeg" {
					t.Errorf("unexpected request method or Accept header: %s, %q", request.Method, request.Header.Get("Accept"))
				}
				// MIME 不作为格式依据，实际字节必须解码并重新编码为 PNG。
				response := marketIconResponse(http.StatusOK, body, int64(len(payload)))
				response.Header.Set("Content-Type", "application/octet-stream")
				return response, nil
			})}
			uri, err := client.LoadIcon(t.Context(), "https://icons.example/icon")
			if err != nil {
				t.Fatalf("LoadIcon() error = %v", err)
			}
			bounds := marketIconDecodeDataURI(t, uri).Bounds()
			if bounds.Dx() != tc.wantWidth || bounds.Dy() != tc.wantHeight {
				t.Fatalf("normalized size = %dx%d, want %dx%d", bounds.Dx(), bounds.Dy(), tc.wantWidth, tc.wantHeight)
			}
			if body.closes != 1 {
				t.Fatalf("body closes = %d, want 1", body.closes)
			}
		})
	}
}

func TestClientLoadIconInputByteBoundary(t *testing.T) {
	pngData := marketIconImageData(t, "png", 2, 2)
	// 标准 PNG 解码忽略 IEND 后的字节，便于精确构造输入大小边界而不改变像素。
	payload := append(bytes.Clone(pngData), make([]byte, maxMarketIconBytes-len(pngData))...)
	for _, contentLength := range []int64{maxMarketIconBytes, -1} {
		name := "declared length"
		if contentLength < 0 {
			name = "unknown length"
		}
		t.Run(name, func(t *testing.T) {
			body := &marketIconTestBody{reader: bytes.NewReader(payload)}
			client := &Client{HTTPClient: marketIconRoundTripFunc(func(*http.Request) (*http.Response, error) {
				return marketIconResponse(http.StatusOK, body, contentLength), nil
			})}
			uri, err := client.LoadIcon(t.Context(), "https://icons.example/icon")
			if err != nil || uri == "" || body.bytes != maxMarketIconBytes || body.closes != 1 {
				t.Fatalf("exact byte limit: error=%v URI bytes=%d read=%d closes=%d", err, len(uri), body.bytes, body.closes)
			}
		})
	}
}

func TestClientLoadIconRejectsInvalidResponses(t *testing.T) {
	validPNG := marketIconImageData(t, "png", 2, 2)
	validJPEG := marketIconImageData(t, "jpeg", 2, 2)
	for _, tc := range []struct {
		name       string
		status     int
		payload    []byte
		contentLen int64
		wantReads  int
	}{
		{name: "non-success status", status: http.StatusNotFound, payload: validPNG},
		{name: "empty bytes", status: http.StatusOK},
		{name: "garbage bytes", status: http.StatusOK, payload: []byte("not an image"), wantReads: 12},
		{name: "unsupported GIF", status: http.StatusOK, payload: marketIconImageData(t, "gif", 2, 2), wantReads: -1},
		{name: "unsupported SVG", status: http.StatusOK, payload: []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`), wantReads: -1},
		{name: "truncated PNG", status: http.StatusOK, payload: validPNG[:len(validPNG)-4], wantReads: -1},
		{name: "truncated JPEG", status: http.StatusOK, payload: validJPEG[:len(validJPEG)/2], wantReads: -1},
		{name: "declared input too large", status: http.StatusOK, payload: validPNG, contentLen: maxMarketIconBytes + 1},
		{name: "stream exceeds input limit", status: http.StatusOK, payload: bytes.Repeat([]byte("x"), 2*maxMarketIconBytes), contentLen: -1, wantReads: maxMarketIconBytes + 1},
		{name: "understated input length", status: http.StatusOK, payload: bytes.Repeat([]byte("x"), 2*maxMarketIconBytes), contentLen: 1, wantReads: maxMarketIconBytes + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := &marketIconTestBody{reader: bytes.NewReader(tc.payload)}
			contentLength := tc.contentLen
			if contentLength == 0 {
				contentLength = int64(len(tc.payload))
			}
			client := &Client{HTTPClient: marketIconRoundTripFunc(func(*http.Request) (*http.Response, error) {
				return marketIconResponse(tc.status, body, contentLength), nil
			})}
			uri, err := client.LoadIcon(t.Context(), "https://icons.example/icon")
			if !errors.Is(err, ErrFetch) || uri != "" || body.closes != 1 {
				t.Fatalf("invalid response: error=%v URI bytes=%d closes=%d", err, len(uri), body.closes)
			}
			if tc.wantReads >= 0 && body.bytes != tc.wantReads {
				t.Fatalf("read bytes = %d, want %d", body.bytes, tc.wantReads)
			}
		})
	}
}

// 只修改 PNG IHDR 并修正 CRC，异常尺寸不需要真正分配或编码巨大图片。
func marketIconPNGHeader(t *testing.T, width, height uint32) []byte {
	t.Helper()
	data := bytes.Clone(marketIconImageData(t, "png", 1, 1)[:33])
	binary.BigEndian.PutUint32(data[16:20], width)
	binary.BigEndian.PutUint32(data[20:24], height)
	binary.BigEndian.PutUint32(data[29:33], crc32.ChecksumIEEE(data[12:29]))
	return data
}

func marketIconJPEGHeader(t *testing.T, width, height uint16) []byte {
	t.Helper()
	data := bytes.Clone(marketIconImageData(t, "jpeg", 1, 1))
	for offset := 2; offset+4 <= len(data); {
		marker := data[offset+1]
		length := int(binary.BigEndian.Uint16(data[offset+2 : offset+4]))
		if length < 2 || offset+2+length > len(data) {
			break
		}
		if marker == 0xc0 {
			binary.BigEndian.PutUint16(data[offset+5:offset+7], height)
			binary.BigEndian.PutUint16(data[offset+7:offset+9], width)
			return data
		}
		offset += 2 + length
	}
	t.Fatal("JPEG fixture has no SOF0 header")
	return nil
}

func TestClientLoadIconRejectsExcessiveDimensions(t *testing.T) {
	for _, tc := range []struct {
		name    string
		payload []byte
	}{
		{name: "zero PNG width", payload: marketIconPNGHeader(t, 0, 1)},
		{name: "zero PNG height", payload: marketIconPNGHeader(t, 1, 0)},
		{name: "PNG width limit", payload: marketIconPNGHeader(t, maxMarketIconSide+1, 1)},
		{name: "PNG height limit", payload: marketIconPNGHeader(t, 1, maxMarketIconSide+1)},
		{name: "PNG pixel limit", payload: marketIconPNGHeader(t, 2048, 513)},
		{name: "malicious PNG dimensions", payload: marketIconPNGHeader(t, 0x7fffffff, 0x7fffffff)},
		{name: "JPEG side limit", payload: marketIconJPEGHeader(t, 65535, 1)},
		{name: "JPEG pixel limit", payload: marketIconJPEGHeader(t, 2048, 513)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &Client{HTTPClient: marketIconRoundTripFunc(func(*http.Request) (*http.Response, error) {
				return marketIconResponse(http.StatusOK, io.NopCloser(bytes.NewReader(tc.payload)), int64(len(tc.payload))), nil
			})}
			uri, err := client.LoadIcon(t.Context(), "https://icons.example/icon")
			if !errors.Is(err, ErrFetch) || uri != "" {
				t.Fatalf("excessive dimensions: error=%v URI bytes=%d", err, len(uri))
			}
			decoderRejectsHeader := strings.HasPrefix(tc.name, "zero") || tc.name == "malicious PNG dimensions"
			if !decoderRejectsHeader && !strings.Contains(err.Error(), "dimensions exceed limits") {
				t.Fatalf("excessive dimensions were not rejected before full decode: %v", err)
			}
		})
	}
}

func TestClientLoadIconEndpoints(t *testing.T) {
	payload := marketIconImageData(t, "png", 2, 2)
	for _, tc := range []struct {
		name     string
		endpoint string
		allowed  bool
	}{
		{name: "HTTPS", endpoint: "https://icons.example/icon.png", allowed: true},
		{name: "HTTPS query and fragment", endpoint: "https://icons.example/icon.png?v=2#icon", allowed: true},
		{name: "loopback IPv4 HTTP", endpoint: "http://127.0.0.1:8080/icon.png", allowed: true},
		{name: "loopback IPv6 HTTP", endpoint: "http://[::1]:8080/icon.png", allowed: true},
		{name: "localhost HTTP", endpoint: "http://localhost/icon.png", allowed: true},
		{name: "empty"},
		{name: "relative path", endpoint: "/icon.png"},
		{name: "scheme relative", endpoint: "//icons.example/icon.png"},
		{name: "file scheme", endpoint: "file:///icon.png"},
		{name: "data scheme", endpoint: "data:image/png;base64,AA=="},
		{name: "remote HTTP", endpoint: "http://icons.example/icon.png"},
		{name: "non-loopback HTTP", endpoint: "http://192.0.2.1/icon.png"},
		{name: "credentials", endpoint: "https://user:password@icons.example/icon.png"},
		{name: "userinfo only", endpoint: "https://user@icons.example/icon.png"},
		{name: "missing host", endpoint: "https:///icon.png"},
		{name: "port without hostname", endpoint: "https://:443/icon.png"},
		{name: "opaque URL", endpoint: "https:icon.png"},
		{name: "invalid escape", endpoint: "https://icons.example/%zz"},
		{name: "invalid port", endpoint: "https://icons.example:bad/icon.png"},
		{name: "control character", endpoint: "https://icons.example/\nicon.png"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests := 0
			client := &Client{HTTPClient: marketIconRoundTripFunc(func(*http.Request) (*http.Response, error) {
				requests++
				return marketIconResponse(http.StatusOK, io.NopCloser(bytes.NewReader(payload)), int64(len(payload))), nil
			})}
			uri, err := client.LoadIcon(t.Context(), tc.endpoint)
			if tc.allowed {
				if err != nil || uri == "" || requests != 1 {
					t.Fatalf("allowed endpoint: error=%v URI bytes=%d requests=%d", err, len(uri), requests)
				}
				return
			}
			if !errors.Is(err, ErrFetch) || uri != "" || requests != 0 {
				t.Fatalf("invalid endpoint: error=%v URI bytes=%d requests=%d", err, len(uri), requests)
			}
		})
	}
}

func TestClientLoadIconRedirects(t *testing.T) {
	payload := marketIconImageData(t, "png", 2, 2)
	for _, tc := range []struct {
		name       string
		location   string
		allowed    bool
		wantPolicy int
	}{
		{name: "HTTPS redirect", location: "https://cdn.example/icon", allowed: true, wantPolicy: 1},
		{name: "relative redirect", location: "/next", allowed: true, wantPolicy: 1},
		{name: "HTTP redirect", location: "http://cdn.example/icon"},
		{name: "credentials redirect", location: "https://user@cdn.example/icon"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests, policyCalls := 0, 0
			original := &http.Client{
				Transport: marketIconRoundTripFunc(func(request *http.Request) (*http.Response, error) {
					requests++
					if request.URL.Path == "/start" {
						response := marketIconResponse(http.StatusFound, io.NopCloser(strings.NewReader("")), 0)
						response.Header.Set("Location", tc.location)
						return response, nil
					}
					return marketIconResponse(http.StatusOK, io.NopCloser(bytes.NewReader(payload)), int64(len(payload))), nil
				}),
				CheckRedirect: func(*http.Request, []*http.Request) error {
					policyCalls++
					return nil
				},
			}
			client := &Client{HTTPClient: original}
			uri, err := client.LoadIcon(t.Context(), "https://icons.example/start")
			if tc.allowed {
				if err != nil || uri == "" || requests != 2 {
					t.Fatalf("valid redirect: error=%v URI bytes=%d requests=%d", err, len(uri), requests)
				}
			} else if !errors.Is(err, ErrFetch) || uri != "" {
				t.Fatalf("invalid redirect: error=%v URI bytes=%d", err, len(uri))
			}
			if policyCalls != tc.wantPolicy {
				t.Fatalf("original redirect policy calls=%d, want %d", policyCalls, tc.wantPolicy)
			}
		})
	}
}

func TestMarketIconSharesRateLimitWithCatalog(test *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	var calls int
	client := &Client{
		CatalogURL: "https://icons.example/catalog.json", Now: func() time.Time { return now },
		HTTPClient: marketIconRoundTripFunc(func(*http.Request) (*http.Response, error) {
			calls++
			return marketIconResponse(http.StatusTooManyRequests, http.NoBody, 0), nil
		}),
	}
	if _, err := client.LoadIcon(test.Context(), "https://icons.example/one"); !errors.Is(err, ErrRateLimited) {
		test.Fatal(err)
	}
	if _, err := client.Refresh(test.Context()); !errors.Is(err, ErrRateLimited) || calls != 1 {
		test.Fatalf("图标限流后仍请求同源目录，错误 %v，请求 %d 次", err, calls)
	}
	now = now.Add(time.Minute)
	if _, err := client.Refresh(test.Context()); !errors.Is(err, ErrRateLimited) || calls != 2 {
		test.Fatalf("冷却结束后没有重试目录，错误 %v，请求 %d 次", err, calls)
	}
	if _, err := client.LoadIcon(test.Context(), "https://ICONS.example/two"); !errors.Is(err, ErrRateLimited) || calls != 2 {
		test.Fatalf("目录限流后仍请求同源图标，错误 %v，请求 %d 次", err, calls)
	}
}

func TestMarketRateLimitFollowsRedirectHost(test *testing.T) {
	var originCalls, cdnCalls int
	client := &Client{HTTPClient: &http.Client{Transport: marketIconRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Host == "cdn.example" {
			cdnCalls++
			return marketIconResponse(http.StatusTooManyRequests, http.NoBody, 0), nil
		}
		originCalls++
		response := marketIconResponse(http.StatusFound, http.NoBody, 0)
		response.Header.Set("Location", "https://cdn.example/icon")
		return response, nil
	})}}
	for range 2 {
		if _, err := client.LoadIcon(test.Context(), "https://icons.example/start"); !errors.Is(err, ErrRateLimited) {
			test.Fatal(err)
		}
	}
	if originCalls != 2 || cdnCalls != 1 {
		test.Fatalf("重定向应只暂停目标主机，来源请求 %d 次，目标请求 %d 次", originCalls, cdnCalls)
	}
}

func TestClientLoadIconErrorsAndCancellation(t *testing.T) {
	t.Run("nil client", func(t *testing.T) {
		var client *Client
		if _, err := client.LoadIcon(t.Context(), "https://icons.example/icon"); !errors.Is(err, ErrFetch) {
			t.Fatalf("nil client error=%v", err)
		}
	})

	t.Run("before request", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		client := &Client{HTTPClient: marketIconRoundTripFunc(func(*http.Request) (*http.Response, error) {
			t.Error("pre-canceled request reached the transport")
			return nil, context.Canceled
		})}
		if _, err := client.LoadIcon(ctx, "https://icons.example/icon"); !errors.Is(err, ErrFetch) || !errors.Is(err, context.Canceled) {
			t.Fatalf("pre-canceled error=%v", err)
		}
	})

	t.Run("while request waits", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			entered := make(chan struct{})
			client := &Client{HTTPClient: marketIconRoundTripFunc(func(request *http.Request) (*http.Response, error) {
				close(entered)
				<-request.Context().Done()
				return nil, request.Context().Err()
			})}
			result := make(chan error, 1)
			go func() {
				_, err := client.LoadIcon(ctx, "https://icons.example/icon")
				result <- err
			}()
			<-entered
			cancel()
			if err := <-result; !errors.Is(err, ErrFetch) || !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled request error=%v", err)
			}
		})
	})

	t.Run("request timeout", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			attempts := 0
			client := &Client{
				RequestTimeout: time.Second,
				HTTPClient: marketIconRoundTripFunc(func(request *http.Request) (*http.Response, error) {
					attempts++
					<-request.Context().Done()
					return nil, request.Context().Err()
				}),
			}
			if _, err := client.LoadIcon(t.Context(), "https://icons.example/icon"); !errors.Is(err, ErrFetch) || !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("timeout error=%v", err)
			}
			if attempts != requestAttempts {
				t.Fatalf("timeout attempts=%d, want %d", attempts, requestAttempts)
			}
		})
	})

	t.Run("body read error", func(t *testing.T) {
		failure := errors.New("test body read failed")
		body := &marketIconTestBody{reader: marketIconReaderFunc(func([]byte) (int, error) { return 0, failure })}
		client := &Client{HTTPClient: marketIconRoundTripFunc(func(*http.Request) (*http.Response, error) {
			return marketIconResponse(http.StatusOK, body, -1), nil
		})}
		uri, err := client.LoadIcon(t.Context(), "https://icons.example/icon")
		if !errors.Is(err, ErrFetch) || !errors.Is(err, failure) || uri != "" || body.closes != 1 {
			t.Fatalf("body read error=%v URI bytes=%d closes=%d", err, len(uri), body.closes)
		}
	})

	t.Run("cancel during body read", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		payload := marketIconImageData(t, "png", 2, 2)
		body := &marketIconTestBody{reader: marketIconReaderFunc(func(data []byte) (int, error) {
			cancel()
			return copy(data, payload), io.EOF
		})}
		client := &Client{HTTPClient: marketIconRoundTripFunc(func(*http.Request) (*http.Response, error) {
			return marketIconResponse(http.StatusOK, body, -1), nil
		})}
		uri, err := client.LoadIcon(ctx, "https://icons.example/icon")
		if !errors.Is(err, context.Canceled) || uri != "" || body.closes != 1 {
			t.Fatalf("body cancellation error=%v URI bytes=%d closes=%d", err, len(uri), body.closes)
		}
	})
}

type marketIconReaderFunc func([]byte) (int, error)

func (read marketIconReaderFunc) Read(data []byte) (int, error) { return read(data) }

func TestClientLoadIconHTTPResponse(t *testing.T) {
	payload := marketIconImageData(t, "jpeg", 24, 48)
	client := &Client{HTTPClient: marketIconRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		recorder := httptest.NewRecorder()
		http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
			writer.Header().Set("Content-Type", "image/jpeg")
			if _, err := writer.Write(payload); err != nil {
				t.Errorf("write fixture: %v", err)
			}
		}).ServeHTTP(recorder, request)
		return recorder.Result(), nil
	})}
	uri, err := client.LoadIcon(t.Context(), "http://127.0.0.1/icon")
	if err != nil {
		t.Fatal(err)
	}
	if bounds := marketIconDecodeDataURI(t, uri).Bounds(); bounds.Dx() != 24 || bounds.Dy() != 48 {
		t.Fatalf("JPEG response normalized to %v", bounds)
	}
}
