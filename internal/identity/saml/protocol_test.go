package saml

import (
	"cmp"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"errors"
	"math/big"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/beevik/etree"
	"github.com/crewjam/saml"
	"github.com/crewjam/saml/xmlenc"
	dsig "github.com/russellhaering/goxmldsig"
)

const (
	providerEntity = "https://idp.example/metadata"
	providerSignOn = "https://idp.example/sso"
	serviceEntity  = "https://olp.example/api/v1/saml/metadata"
	serviceConsume = "https://olp.example/api/v1/saml/acs"
	requestID      = "id-request-1"
	subject        = "ada@example.com"
)

var instant = time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)

type signer struct {
	key         crypto.Signer
	certificate *x509.Certificate
}

func certify(t *testing.T, public crypto.PublicKey, issuer crypto.Signer, from, until time.Time) *x509.Certificate {
	t.Helper()
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "identity provider"}, NotBefore: from, NotAfter: until}
	encoded, err := x509.CreateCertificate(rand.Reader, template, template, public, issuer)
	if err != nil {
		t.Fatal(err)
	}
	certificate, err := x509.ParseCertificate(encoded)
	if err != nil {
		t.Fatal(err)
	}
	return certificate
}

func newSigner(t *testing.T, from, until time.Time) *signer {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return &signer{key: key, certificate: certify(t, key.Public(), key, from, until)}
}

func (s *signer) sign(t *testing.T, element *etree.Element, algorithm string) *etree.Element {
	t.Helper()
	if s == nil {
		return nil
	}
	context, err := dsig.NewSigningContext(s.key, [][]byte{s.certificate.Raw})
	if err != nil {
		t.Fatal(err)
	}
	context.Canonicalizer = dsig.MakeC14N10ExclusiveCanonicalizerWithPrefixList("")
	if err := context.SetSignatureMethod(cmp.Or(algorithm, dsig.ECDSASHA256SignatureMethod)); err != nil {
		t.Fatal(err)
	}
	signed, err := context.SignEnveloped(element)
	if err != nil {
		t.Fatal(err)
	}
	children := signed.ChildElements()
	return children[len(children)-1]
}

func keyDescriptor(use string, certificate *x509.Certificate) string {
	return `<KeyDescriptor use="` + use + `"><KeyInfo xmlns="` + signatureNS + `"><X509Data><X509Certificate>` +
		base64.StdEncoding.EncodeToString(certificate.Raw) + `</X509Certificate></X509Data></KeyInfo></KeyDescriptor>`
}

func signOn(binding, location string) string {
	return `<SingleSignOnService Binding="` + binding + `" Location="` + location + `"/>`
}

func descriptor(children ...string) string {
	return `<EntityDescriptor xmlns="` + metadataNS + `" entityID="` + providerEntity + `"><IDPSSODescriptor protocolSupportEnumeration="` + protocolNS + `">` +
		strings.Join(children, "") + `</IDPSSODescriptor></EntityDescriptor>`
}

func trust(t *testing.T, keys string) (*saml.ServiceProvider, Metadata) {
	t.Helper()
	metadata, err := ParseMetadata([]byte(descriptor(keys, signOn(saml.HTTPRedirectBinding, providerSignOn))))
	if err != nil {
		t.Fatal(err)
	}
	consume, err := url.Parse(serviceConsume)
	if err != nil {
		t.Fatal(err)
	}
	return &saml.ServiceProvider{EntityID: serviceEntity, AcsURL: *consume, IDPMetadata: metadata.Entity, Clock: dsig.NewFakeClockAt(instant)}, metadata
}

type issue struct {
	assertionID, destination, audience, recipient, inResponseTo, nameIDFormat, algorithm string
	age, lifetime                                                                        time.Duration
	reshape                                                                              func(assertion *etree.Element)
	omitResponseCertificate                                                              bool
}

func respond(t *testing.T, assertionSigner, responseSigner *signer, i issue) []byte {
	t.Helper()
	issued := instant.Add(-i.age)
	expires := issued.Add(cmp.Or(i.lifetime, 5*time.Minute))
	assert := func(signature *etree.Element) *saml.Assertion {
		return &saml.Assertion{
			ID: cmp.Or(i.assertionID, "id-assertion-1"), IssueInstant: issued, Version: "2.0",
			Issuer:    saml.Issuer{Value: providerEntity},
			Signature: signature,
			Subject: &saml.Subject{
				NameID: &saml.NameID{Format: cmp.Or(i.nameIDFormat, string(saml.PersistentNameIDFormat)), Value: subject},
				SubjectConfirmations: []saml.SubjectConfirmation{{
					Method: "urn:oasis:names:tc:SAML:2.0:cm:bearer",
					SubjectConfirmationData: &saml.SubjectConfirmationData{
						InResponseTo: cmp.Or(i.inResponseTo, requestID), NotOnOrAfter: expires, Recipient: cmp.Or(i.recipient, serviceConsume),
					},
				}},
			},
			Conditions: &saml.Conditions{
				NotBefore: issued, NotOnOrAfter: expires,
				AudienceRestrictions: []saml.AudienceRestriction{{Audience: saml.Audience{Value: cmp.Or(i.audience, serviceEntity)}}},
			},
			AuthnStatements: []saml.AuthnStatement{{
				AuthnInstant: issued, SessionIndex: "session-1",
				AuthnContext: saml.AuthnContext{AuthnContextClassRef: &saml.AuthnContextClassRef{Value: "urn:oasis:names:tc:SAML:2.0:ac:classes:PasswordProtectedTransport"}},
			}},
		}
	}
	shaped := func(signature *etree.Element) *etree.Element {
		element := assert(signature).Element()
		if i.reshape != nil {
			i.reshape(element)
		}
		return element
	}
	assertion := shaped(assertionSigner.sign(t, shaped(nil), i.algorithm))
	response := func(signature *etree.Element) *etree.Element {
		element := (&saml.Response{
			ID: "id-response-1", InResponseTo: cmp.Or(i.inResponseTo, requestID), Version: "2.0", IssueInstant: instant,
			Destination: cmp.Or(i.destination, serviceConsume), Issuer: &saml.Issuer{Value: providerEntity},
			Status:    saml.Status{StatusCode: saml.StatusCode{Value: saml.StatusSuccess}},
			Signature: signature,
		}).Element()
		element.AddChild(assertion.Copy())
		return element
	}
	document := etree.NewDocument()
	signature := responseSigner.sign(t, response(nil), i.algorithm)
	if i.omitResponseCertificate {
		signature.RemoveChild(signature.SelectElement("KeyInfo"))
	}
	document.SetRoot(response(signature))
	raw, err := document.WriteToBytes()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestVerifyPreservesEncryptedAttributes(t *testing.T) {
	t.Parallel()
	provider := newSigner(t, instant.Add(-time.Hour), instant.Add(time.Hour))
	service, metadata := trust(t, keyDescriptor("signing", provider.certificate))
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	service.Key = key
	service.Certificate = certify(t, key.Public(), key, instant.Add(-time.Hour), instant.Add(time.Hour))
	attribute := []byte(`<saml:Attribute xmlns:saml="` + assertionNS + `" Name="email"><saml:AttributeValue>` + subject + `</saml:AttributeValue></saml:Attribute>`)
	legacy := xmlenc.OAEP()
	legacy.DigestMethod = xmlenc.SHA1
	for _, encryption := range []xmlenc.RSA{legacy, xmlenc.OAEP_SHA256()} {
		t.Run(encryption.Algorithm(), func(t *testing.T) {
			encrypted, err := encryption.Encrypt(service.Certificate, attribute, nil)
			if err != nil {
				t.Fatal(err)
			}
			raw := respond(t, provider, nil, issue{reshape: func(assertion *etree.Element) {
				statement := assertion.CreateElement("saml:AttributeStatement")
				statement.CreateElement("saml:EncryptedAttribute").AddChild(encrypted.Copy())
			}})

			assertion, err := Verify(service, metadata, raw, requestID, instant)
			if err != nil {
				t.Fatal(err)
			}
			attributes, err := Attributes(assertion)
			if err != nil || !slices.Equal(attributes["email"], []string{subject}) {
				t.Fatalf("encrypted email claim = %v, error = %v", attributes["email"], err)
			}
		})
	}
}

func TestBoundedXMLRefusesAmbiguousDocuments(t *testing.T) {
	nested := func(depth int) string {
		return strings.Repeat("<a>", depth) + strings.Repeat("</a>", depth)
	}
	exactMaxXML := `<a>` + strings.Repeat("b", MaxXML-len(`<a></a>`)) + `</a>`
	for raw, accepted := range map[string]bool{
		`<?xml version="1.0"?><a ID="one"><b ID="two"/></a>`: true,
		nested(48):                                     true,
		nested(49):                                     false,
		`<a ID="one"><b ID="one"/></a>`:                false,
		`<a ID="one"><b Id="one"/></a>`:                false,
		`<a ID="one"><b id="one"/></a>`:                false,
		`<a ID=""/>`:                                   false,
		`<a id=""/>`:                                   false,
		`<a b="1" b="2"/>`:                             false,
		`<a/><b/>`:                                     false,
		`<a/>trailing`:                                 false,
		`leading<a/>`:                                  false,
		`<a/><?xml-stylesheet href="x"?>`:              false,
		`<a><?xml version="1.0"?></a>`:                 false,
		`<!DOCTYPE a [<!ENTITY b "c">]><a>&b;</a>`:     false,
		exactMaxXML:                                    true,
		`<a>` + strings.Repeat("b", MaxXML) + `</a>`:   false,
		`<a>` + strings.Repeat("<b/>", 16383) + `</a>`: true,
		`<a>` + strings.Repeat("<b/>", 16384) + `</a>`: false,
		`<a>`: false,
		``:    false,
	} {
		if err := BoundedXML([]byte(raw)); (err == nil) != accepted {
			t.Errorf("%.48s: accepted=%v, want %v", raw, err == nil, accepted)
		}
	}
}

func TestAttributesRefusesAmbiguousStatements(t *testing.T) {
	statement := func(attributes ...saml.Attribute) *saml.Assertion {
		return &saml.Assertion{AttributeStatements: []saml.AttributeStatement{{Attributes: attributes}}}
	}
	values := func(name string, values ...saml.AttributeValue) saml.Attribute {
		return saml.Attribute{Name: name, Values: values}
	}
	got, err := Attributes(statement(values("groups", saml.AttributeValue{Value: "admins"}, saml.AttributeValue{Value: "billing"}), values("empty")))
	if want := map[string][]string{"groups": {"admins", "billing"}, "empty": {}}; err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, %v, want %v", got, err, want)
	}
	for name, assertion := range map[string]*saml.Assertion{
		"a repeated attribute":    statement(values("groups", saml.AttributeValue{Value: "viewers"}), values("groups", saml.AttributeValue{Value: "admins"})),
		"an unnamed attribute":    statement(values("", saml.AttributeValue{Value: "admins"})),
		"a NUL inside a value":    statement(values("groups", saml.AttributeValue{Value: "admins\x00"})),
		"a name identifier value": statement(values("groups", saml.AttributeValue{NameID: &saml.NameID{Value: "admins"}})),
	} {
		if _, err := Attributes(assertion); !errors.Is(err, ErrDocument) {
			t.Errorf("%s: got %v, want %v", name, err, ErrDocument)
		}
	}
}
