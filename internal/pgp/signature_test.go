package pgp

import (
	"bytes"
	"crypto"
	"crypto/rsa"
	"crypto/sha1"
	"encoding/binary"
	"slices"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/model"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	//lint:ignore SA1019 some old signatures use it
	"golang.org/x/crypto/ripemd160"
)

// signV3 makes a signature in the format of PGP 2 and 5, which nothing writes
// any more, over what begin has.
func signV3(t *testing.T, key *packet.PrivateKey, kind packet.SignatureType, hash byte, begin ...[]byte) []byte {
	t.Helper()
	created := binary.BigEndian.AppendUint32(nil, uint32(time.Date(1999, 12, 31, 12, 0, 0, 0, time.UTC).Unix()))
	h, id, digestInfo := sha1.New(), crypto.SHA1, []byte(nil)
	if hash == hashRIPEMD160 {
		h, id, digestInfo = ripemd160.New(), 0, ripemdPrefix
	}
	for _, b := range begin {
		h.Write(b)
	}
	h.Write([]byte{byte(kind)})
	h.Write(created)
	sum := h.Sum(nil)
	number, err := rsa.SignPKCS1v15(nil, key.PrivateKey.(*rsa.PrivateKey), id, slices.Concat(digestInfo, sum))
	if err != nil {
		t.Fatal(err)
	}
	body := append([]byte{3, 5, byte(kind)}, created...)
	body = binary.BigEndian.AppendUint64(body, key.KeyId)
	body = append(body, byte(key.PubKeyAlgo), hash, sum[0], sum[1])
	return appendMPI(body, number)
}

func TestOldSignaturesVerify(t *testing.T) {
	ralf := gnupg()[1]
	c := contextOf(nil, ralf.Public())
	for _, hash := range []byte{hashSHA1, hashRIPEMD160} {
		armored, err := enarmor(typeSignature, join(rawPacket{tagSignature, signV3(t, ralf.primary.PrivateKey, packet.SigTypeBinary, hash, []byte(gnupgEntity))}))
		if err != nil {
			t.Fatal(err)
		}
		got := Open(signedMail("ralf@lowmail.test", gnupgEntity, armored), c, "ralf@lowmail.test").Info.Signature
		if got.State != model.SignatureVerified || *got.KeyID != ralf.Public().KeyIDs()[0] || *got.Created != 946641600000 {
			t.Error(got)
		}
		if got := signatureState(t, Open(signedMail("ralf@lowmail.test", gnupgEntity+"x", armored), c, "ralf@lowmail.test")); got != model.SignatureBad {
			t.Error(got)
		}
	}

	// A key that is put together that way.
	primary, sub := ralf.Public().primary, ralf.Public().encryptionKeys()[0]
	var keys [2][]byte
	var hashed [2]bytes.Buffer
	for i, k := range []*packet.PublicKey{primary, sub} {
		var err error
		if keys[i], err = keyBody(k); err != nil {
			t.Fatal(err)
		}
		if err := k.SerializeForHash(&hashed[i]); err != nil {
			t.Fatal(err)
		}
	}
	const id = "Ralf <ralf@old.test>"
	for _, hash := range []byte{hashSHA1, hashRIPEMD160} {
		over := func(kind packet.SignatureType, what ...[]byte) rawPacket {
			return rawPacket{tagSignature, signV3(t, ralf.primary.PrivateKey, kind, hash, append([][]byte{hashed[0].Bytes()}, what...)...)}
		}
		old := []rawPacket{
			{tagPublicKey, keys[0]},
			{tagUserID, []byte(id)}, over(packet.SigTypePositiveCert, []byte(id)),
			{tagPublicSubkey, keys[1]}, over(packet.SigTypeSubkeyBinding, hashed[1].Bytes()),
		}
		read, err := ReadPublicKey(join(old...))
		if err != nil || !read.Names("ralf@old.test") || !read.CanEncrypt() {
			t.Fatal(read, err)
		}
		if again, err := read.Minimal("ralf@old.test"); err != nil || !bytes.Equal(again, join(old...)) {
			t.Error("the key changed on its way", err)
		}
		// Revoked, the subkey or all of it.
		revoked, err := ReadPublicKey(join(append(old, over(packet.SigTypeSubkeyRevocation, hashed[1].Bytes()))...))
		if err != nil || len(revoked.subkeys[0].signatures) != 2 || slices.Contains(revoked.encryptionKeys(), revoked.subkeys[0].key) {
			t.Error("the revocation of the subkey does not count", err)
		}
		revoked, err = ReadPublicKey(join(slices.Insert(old, 1, over(packet.SigTypeKeyRevocation))...))
		if err != nil || revoked.CanEncrypt() {
			t.Error("the revocation does not count", err)
		}
	}
}
