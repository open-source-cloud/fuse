package fiscal

import (
	"context"
	"encoding/base64"
	"io/fs"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/text/encoding/charmap"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/functions/ai"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

func sample(t *testing.T, name string) string {
	t.Helper()
	data, err := fs.ReadFile(os.DirFS("testdata"), name)
	require.NoError(t, err)
	return string(data)
}

// readXML runs read-xml with the given input.
func readXML(t *testing.T, store *files.Store, values map[string]any) workflow.FunctionOutput {
	t.Helper()
	input, err := workflow.NewFunctionInputWith(values)
	require.NoError(t, err)
	result, err := New(store, nil, ai.NopUsageRecorder{}).Functions[0].Function(&workflow.ExecutionInfo{Input: input})
	require.NoError(t, err)
	require.False(t, result.Async)
	return result.Output
}

func readContent(t *testing.T, content string) map[string]any {
	t.Helper()
	out := readXML(t, nil, map[string]any{"content": content})
	require.Equal(t, workflow.FunctionSuccess, out.Status, "%v", out.Data)
	return out.Data
}

func firstNote(t *testing.T, content string) map[string]any {
	t.Helper()
	return readContent(t, content)["notes"].([]any)[0].(map[string]any)
}

// get reads a nested field such as "issuer.taxId".
func get(t *testing.T, from map[string]any, path string) any {
	t.Helper()
	head, rest, nested := strings.Cut(path, ".")
	if !nested {
		return from[head]
	}
	child, ok := from[head].(map[string]any)
	require.True(t, ok, "no object at %s", head)
	return get(t, child, rest)
}

func assertFields(t *testing.T, note map[string]any, want map[string]any) {
	t.Helper()
	for path, value := range want {
		assert.Equal(t, value, get(t, note, path), path)
	}
}

func TestReadXML_NFe(t *testing.T) {
	data := readContent(t, sample(t, "nfe.xml"))

	assert.Equal(t, "nfe", data["layout"])
	assert.Equal(t, 1, data["count"])
	note := data["notes"].([]any)[0].(map[string]any)
	assertFields(t, note, map[string]any{
		"kind": "nfe", "status": "authorized", "environment": "production", "direction": "out", "currency": "BRL",
		"number": "1234", "series": "1", "issuedAt": "2026-12-10T09:30:00-03:00",
		"issuer.taxId": "11222333000181", "issuer.name": "LOJA INVENTADA LTDA", "issuer.address.cityCode": "4106902",
		"recipient.taxId": "52998224725", "protocol.number": "141260000000001",
		"totals.products": "100.00", "totals.freight": "12.30", "totals.total": "112.30",
		"taxes.icms.amount": "19.50", "taxes.ibs.amount": "0.08", "taxes.cbs.amount": "0.71",
		"texts.additionalInfo": "Pedido 77. Entregar pela manha.",
		"warnings":             []any{},
	})
	items := note["items"].([]any)
	require.Len(t, items, 2)
	assertFields(t, items[0].(map[string]any), map[string]any{
		"number": "1", "description": "CANECA", "quantity": "3.0000", "unitPrice": "33.3333333333", "total": "100.00",
		"taxes.icms.cst": "00", "taxes.icms.rate": "19.5000", "taxes.pis.amount": "1.33",
		"taxes.ibsCbs.classification": "000001", "taxes.cbs.rate": "0.9000",
	})
	assert.Equal(t, []any{map[string]any{"number": "001", "dueDate": "2027-01-10", "amount": "112.30"}}, note["installments"])
	assert.Equal(t, []any{map[string]any{"methodCode": "15", "amount": "112.30"}}, note["payments"])
}

func TestReadXML_NationalNFSe(t *testing.T) {
	data := readContent(t, sample(t, "nfse.xml"))

	assert.Equal(t, "nfse-nacional", data["layout"])
	assertFields(t, data["notes"].([]any)[0].(map[string]any), map[string]any{
		"kind": "nfse", "number": "15", "competence": "2026-12-11", "rps.number": "9",
		"issuer.taxId": "11222333000181", "issuer.address.state": "PR",
		"recipient.taxId": "12ABC34501DE35", "recipient.address.cityCode": "3550308", "recipient.address.street": "AVENIDA DE EXEMPLO",
		"service.description": "Desenvolvimento de sistema", "service.nationalCode": "010101",
		"totals.total": "1000.00", "totals.withheld": "15.00", "totals.net": "985.00",
		"taxes.iss.amount": "50.00", "taxes.irrf.withheld": "15.00", "taxes.cbs.amount": "8.55",
		"warnings": []any{},
	})
}

func TestReadXML_ABRASF(t *testing.T) {
	data := readContent(t, sample(t, "abrasf-v1.xml"))

	assert.Equal(t, "abrasf", data["layout"])
	require.Equal(t, 2, data["count"])
	assertFields(t, data["notes"].([]any)[0].(map[string]any), map[string]any{
		"number": "202600000000007", "status": "authorized", "issuedAt": "2026-12-01T08:00:00",
		"issuer.taxId": "11222333000181", "recipient.taxId": "52998224725", "service.description": "Suporte mensal",
		"totals.total": "1234.50", "taxes.iss.amount": "61.73", "taxes.iss.withholdingCode": "2",
	})
	assert.Equal(t, "canceled", data["notes"].([]any)[1].(map[string]any)["status"])

	assertFields(t, firstNote(t, sample(t, "abrasf-v2.xml")), map[string]any{
		"number": "31", "competence": "2026-12-01", "issuer.taxId": "11222333000181", "issuer.name": "OFICINA INVENTADA LTDA",
		"recipient.taxId": "12ABC34501DE35", "recipient.name": "CLIENTE INVENTADO SA", "totals.total": "500.00",
		"totals.net": "500.00", "taxes.iss.rate": "2.00", "taxes.iss.withholdingCode": "2",
	})
}

func TestReadXML_Warnings(t *testing.T) {
	tests := []struct {
		name  string
		old   string
		new   string
		field string
	}{
		{name: "changed item amount", old: "<vProd>100.00</vProd><indTot>", new: "<vProd>90.00</vProd><indTot>", field: "totals.products"},
		{name: "changed number", old: "<nNF>1234<", new: "<nNF>1235<", field: "accessKey"},
		{name: "changed issuer", old: "<CNPJ>11222333000181<", new: "<CNPJ>12ABC34501DE35<", field: "accessKey"},
		{name: "broken key", old: "NFe4126", new: "NFe4226", field: "accessKey"},
		{name: "invalid tax id", old: "52998224725", new: "52998224724", field: "recipient.taxId"},
		{name: "amount that is not a number", old: "<vNF>112.30<", new: "<vNF>1e9<", field: "totals.total"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			content := sample(t, "nfe.xml")
			require.Contains(t, content, tt.old)

			note := firstNote(t, strings.Replace(content, tt.old, tt.new, 1))

			warnings := note["warnings"].([]any)
			require.Len(t, warnings, 1)
			assert.Equal(t, tt.field, warnings[0].(map[string]any)["field"])
		})
	}
}

func TestReadXML_NFCeWithoutProtocol(t *testing.T) {
	content, _, _ := strings.Cut(sample(t, "nfe.xml"), "<protNFe")
	content = strings.Replace(content, "<mod>55<", "<mod>65<", 1) + "</nfeProc>"

	note := firstNote(t, content)

	assert.Equal(t, "nfce", note["kind"])
	assert.Equal(t, "unknown", note["status"], "a note without the protocol may never have been authorized")
}

func TestReadXML_Latin1FromTheObjectStore(t *testing.T) {
	content := strings.Replace(sample(t, "nfe.xml"), `encoding="UTF-8"`, `encoding="ISO-8859-1"`, 1)
	latin1, err := charmap.ISO8859_1.NewEncoder().String(strings.Replace(content, "PESSOA INVENTADA", "JOÃO INVENTADO", 1))
	require.NoError(t, err)
	store := files.New(objectstore.NewMemoryObjectStore())
	_, err = store.Put(context.Background(), "notes/1.xml", []byte(latin1))
	require.NoError(t, err)

	fromStore := readXML(t, store, map[string]any{"file": "notes/1.xml"})
	inline := readXML(t, store, map[string]any{"contentBase64": base64.StdEncoding.EncodeToString([]byte(latin1))})

	require.Equal(t, workflow.FunctionSuccess, fromStore.Status, "%v", fromStore.Data)
	assert.Equal(t, "JOÃO INVENTADO", get(t, fromStore.Data["notes"].([]any)[0].(map[string]any), "recipient.name"))
	assert.Equal(t, fromStore.Data, inline.Data)
}

func TestReadXML_Refused(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    error
	}{
		{name: "nothing", want: files.ErrNoSource},
		{name: "not XML", content: "%PDF-1.7", want: ErrNotXML},
		{name: "cut in the middle", content: "<NFe><infNFe>", want: ErrNotXML},
		{name: "entity attack", content: `<!DOCTYPE a [<!ENTITY x SYSTEM "file:///etc/passwd">]><NFe>&x;</NFe>`, want: ErrDoctype},
		{name: "too deep", content: strings.Repeat("<a>", maxDepth+1) + strings.Repeat("</a>", maxDepth+1), want: ErrTooComplex},
		{name: "cancellation", content: "<procEventoNFe><evento><infEvento/></evento></procEventoNFe>", want: ErrEvent},
		{name: "other layout", content: "<nota><numero>1</numero></nota>", want: ErrUnknownLayout},
		{name: "too large", content: strings.Repeat(" ", int(maxFileSize)+1), want: files.ErrTooLarge},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := readXML(t, nil, map[string]any{"content": tt.content})

			require.Equal(t, workflow.FunctionError, out.Status)
			assert.Contains(t, out.Data["error"], tt.want.Error())
		})
	}
}

func TestTaxIDsAndKeys(t *testing.T) {
	tests := []struct {
		raw  string
		want string
	}{
		{raw: "11.222.333/0001-81", want: "11222333000181"},
		{raw: "12.abc.345/01de-35", want: "12ABC34501DE35"},
		{raw: "529.982.247-25", want: "52998224725"},
		{raw: "11.222.333/0001-82"},
		{raw: "12ABC34501DE36"},
		{raw: "52998224735"},
		{raw: "00000000000000"},
		{raw: "11111111111"},
		{raw: ""},
	}
	for _, tt := range tests {
		t.Run(tt.raw, func(t *testing.T) {
			got, err := toTaxID(tt.raw)

			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.want == "", err != nil)
		})
	}
}

func TestToDecimalAndToDate(t *testing.T) {
	for raw, want := range map[string]string{"1234.50": "1234.50", "1.234,50": "1234.50", "R$ 1.234.567,8": "1234567.8", "12,5": "12.5", "1,234.50": "", "1.23,4": "", "NaN": ""} {
		got, _ := toDecimal(raw)
		assert.Equal(t, want, got, raw)
	}
	for raw, want := range map[string]string{"05/12/2026": "2026-12-05", "2026-12-05": "2026-12-05", "05/12/2026 10:30": "2026-12-05T10:30:00", "2026-12-05T10:00:00-03:00": "2026-12-05T10:00:00-03:00", "31/02/2026": "", "12-05-26": ""} {
		got, _ := toDate(raw)
		assert.Equal(t, want, got, raw)
	}
}
