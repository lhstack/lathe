package generation

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"regexp"
	"strings"
	"unicode/utf8"
)

const svgNS = "http://www.w3.org/2000/svg"
const xlinkNS = "http://www.w3.org/1999/xlink"

var (
	unsafeSVG   = errors.New("SVG 无效或包含不支持的动态内容、外部引用，请使用静态矢量图")
	svgElements = svgNames(`svg title desc defs g path rect circle ellipse line polyline polygon text tspan textPath
		linearGradient radialGradient stop clipPath mask pattern marker symbol use`)
	svgAttributes = svgNames(`id class version role aria-label aria-hidden viewBox preserveAspectRatio width height x y x1 x2 y1 y2
		cx cy r rx ry fx fy fr d points pathLength transform gradientUnits gradientTransform spreadMethod offset
		clipPathUnits maskUnits maskContentUnits markerWidth markerHeight refX refY orient markerUnits
		patternUnits patternContentUnits patternTransform dx dy rotate textLength lengthAdjust startOffset`)
	svgPresentation = svgNames(`fill fill-opacity fill-rule stroke stroke-width stroke-linecap stroke-linejoin stroke-dasharray
		stroke-dashoffset stroke-miterlimit stroke-opacity opacity color clip-path clip-rule mask stop-color stop-opacity
		font-family font-size font-weight font-style text-anchor dominant-baseline letter-spacing word-spacing vector-effect
		paint-order visibility display shape-rendering text-rendering marker-start marker-mid marker-end`)
	localPaint = regexp.MustCompile(`^url\(#[a-zA-Z_][a-zA-Z0-9_.:-]*\)$`)
	localRef   = regexp.MustCompile(`^#[a-zA-Z_][a-zA-Z0-9_.:-]*$`)
)

func svgNames(names string) map[string]bool {
	result := map[string]bool{}
	for _, name := range strings.Fields(names) {
		result[name] = true
	}
	return result
}

// SVG remains an active document when opened outside the app. Accept only a
// bounded static subset, including local paints, not arbitrary XML, CSS or URLs.
func ValidateSVG(data []byte) error {
	if len(data) > 8<<20 || !utf8.Valid(data) {
		return unsafeSVG
	}
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	decoder := xml.NewDecoder(bytes.NewReader(data))
	depth, nodes := 0, 0
	for {
		tok, err := decoder.Token()
		if err == io.EOF && nodes > 0 && depth == 0 {
			return nil
		}
		if err != nil {
			return unsafeSVG
		}
		switch el := tok.(type) {
		case xml.StartElement:
			if depth == 0 && (nodes != 0 || el.Name.Local != "svg") {
				return unsafeSVG
			}
			depth++
			nodes++
			if depth > 96 || nodes > 100000 || el.Name.Space != svgNS || !svgElements[el.Name.Local] || len(el.Attr) > 128 {
				return unsafeSVG
			}
			seen := map[xml.Name]bool{}
			for _, attr := range el.Attr {
				if seen[attr.Name] || !safeSVGAttribute(attr) {
					return unsafeSVG
				}
				seen[attr.Name] = true
			}
		case xml.EndElement:
			depth--
		case xml.CharData:
			if depth == 0 && len(bytes.TrimSpace(el)) != 0 {
				return unsafeSVG
			}
		case xml.ProcInst:
			if el.Target != "xml" || nodes != 0 {
				return unsafeSVG
			}
		case xml.Directive:
			return unsafeSVG
		}
	}
}

func safeSVGAttribute(a xml.Attr) bool {
	name, v := a.Name.Local, strings.TrimSpace(a.Value)
	switch a.Name.Space {
	case "xmlns":
		return name == "xlink" && v == xlinkNS
	case "http://www.w3.org/XML/1998/namespace":
		return name == "space" && (v == "preserve" || v == "default")
	case xlinkNS:
		return name == "href" && localRef.MatchString(v)
	case "":
	default:
		return false
	}
	switch name {
	case "xmlns":
		return v == svgNS
	case "href":
		return localRef.MatchString(v)
	case "style":
		for declaration := range strings.SplitSeq(v, ";") {
			if strings.TrimSpace(declaration) == "" {
				continue
			}
			prop, val, ok := strings.Cut(declaration, ":")
			if !ok || !svgPresentation[strings.TrimSpace(prop)] || !safePaint(strings.TrimSpace(val)) {
				return false
			}
		}
		return true
	}
	return svgAttributes[name] || (svgPresentation[name] && safePaint(v))
}

func safePaint(value string) bool {
	if localPaint.MatchString(value) {
		return true
	}
	if strings.ContainsAny(value, `\/:;@{}<>`) || strings.Contains(strings.ToLower(value), "url") {
		return false
	}
	return true
}
