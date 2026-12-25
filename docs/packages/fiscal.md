# Brazil Fiscal Invoices

Package id: `fuse/pkg/fiscal`

Reads the XML of Brazilian fiscal notes. Every value in the output is copied from the file by code, so
no amount or tax id is ever written by a model ([ADR-0049](../adr/0049-fiscal-notes-read-by-code.md)).

| Function | What it does |
| --- | --- |
| `read-xml` | Reads a note in a known layout. Never calls a model. |
| `read-any-xml` | The same, and asks a model where the fields are when the layout is unknown. |

| `layout` | What it covers |
| --- | --- |
| `nfe` | NF-e and NFC-e 4.00, with or without the protocol, one or many per file. Includes IBS, CBS and IS. |
| `nfse-nacional` | NFS-e of the national system, 1.01. |
| `abrasf` | NFS-e of cities that follow ABRASF 1 or 2, one or many per file. |
| `unknown` | Anything else, usually a city with its own layout. |

## Input

`file` (key in the object store), `content` (the XML as text) or `contentBase64`. Files go up to 10 MiB.
The charset comes from the XML declaration. A file with a DOCTYPE is refused.

## Output

`layout`, `count` and `notes`. A note has the fields the file has, and leaves out the others:

```json
{
  "kind": "nfe",
  "status": "authorized",
  "accessKey": "41261211222333000181550010000012341102030408",
  "number": "1234",
  "issuedAt": "2026-12-10T09:30:00-03:00",
  "currency": "BRL",
  "issuer": { "taxId": "11222333000181", "name": "LOJA INVENTADA LTDA" },
  "recipient": { "taxId": "52998224725", "name": "PESSOA INVENTADA" },
  "items": [{ "description": "CANECA", "quantity": "3.0000", "total": "100.00", "taxes": { "icms": { "amount": "19.50" } } }],
  "totals": { "products": "100.00", "freight": "12.30", "total": "112.30" },
  "taxes": { "icms": { "amount": "19.50" }, "cbs": { "amount": "0.71" } },
  "installments": [{ "number": "001", "dueDate": "2027-01-10", "amount": "112.30" }],
  "texts": { "additionalInfo": "Pedido 77. Entregar pela manha." },
  "warnings": []
}
```

- Amounts, quantities and rates are decimal text with a dot, exactly as in the file. They are not numbers,
  so no digit is lost.
- An NFS-e has `service` instead of `items`. In ABRASF, some cities write a rate of 5% as `0.05` and
  others as `5.00`; the package does not guess which.
- `status` is `authorized`, `canceled`, `denied` or `unknown`. An NF-e without its protocol is `unknown`,
  because it may never have been authorized. A cancellation usually comes in a separate file, so
  `authorized` means authorized when this file was made.
- `warnings` lists what does not add up: a wrong CNPJ, CPF or access key check digit, an access key that
  disagrees with the note, items that do not add up to the total, or a value in a wrong form.

The package does not verify the digital signature, and does not ask the tax authority about the note.
Do both before paying a note from an unknown sender.

## Unknown layouts

`read-any-xml` sends the model the names of the elements and the shape of their values, such as
`prestador/cnpj = 99.999.999/9999-99`. The values themselves stay in the engine. The model answers with
the path of each field, and code reads and checks the value: tax ids by their digits, amounts and dates by
their form. If something does not fit, the model is asked once more, then the node fails.

The checks cannot tell two valid values of the same kind apart, such as the total and the base of a tax.
So `paths` in the output shows where each field was found. Check them once for each city, then give them to
`read-xml` in `paths`, which needs no model:

```json
{ "number": "cabecalho/num_nota", "issuedAt": "cabecalho/dt_emissao", "issuer.taxId": "prestador/@doc", "totals.total": "valor_total" }
```

These four are required. The others are `verificationCode`, `issuer.name`, `recipient.taxId`,
`recipient.name`, `service.description`, `totals.net`, `taxes.iss.base`, `taxes.iss.rate` and
`taxes.iss.amount`. `read-any-xml` also takes `provider`, `model` and `fallbackModels`.

## Free text

`texts` and `service.description` are written by people. To get data out of them, such as an order number,
pass the text to [`ai/extract`](../AI-DATA.md), and treat the result as a suggestion: do not let it replace
an amount or a tax id of the note.
