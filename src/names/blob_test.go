package names

import "testing"

func TestBlob(t *testing.T) {
	checkEq(t, Blob{}.IsValid(), false)
	checkPanic(t, func() Blob { return Blob{}.MustValid() })

	someBlobRef := "sha256-9c4e442687a9959655928e338355eb85ae23ac873148f3cba90cf074ad61ccab"
	someBlobPath := "sha256/9c/4e/442687a9959655928e338355eb85ae23ac873148f3cba90cf074ad61ccab"
	checkEq(t, Blob{someBlobRef}.IsValid(), true)
	checkEq(t, Blob{someBlobRef}.MustValid(), Blob{someBlobRef})
	checkEq(t, Blob{someBlobRef}.String(), Blob{someBlobRef}.name)
	checkEq(t, Blob{someBlobRef}.Path(), someBlobPath)

	checkOk(t, ParseBlobPath, someBlobPath, Blob{someBlobRef})
	checkErr(t, ParseBlobPath, "abc", ErrInvalidBlobName)
	checkPanic(t, func() string { return Blob{"abc"}.Path() })

	checkOk(t, ParseBlob, someBlobRef, Blob{someBlobRef})
	checkErr(t, ParseBlob, "sha256-9c4e442687a9959655928e338355eb85ae23ac873148f3cba90cf074ad61ccax", ErrInvalidBlobName)
	checkErr(t, ParseBlob, "sha256-9c4e442687a9959655928e338355eb85ae23ac873148f3cba90cf074ad61cc", ErrInvalidBlobName)
	checkErr(t, ParseBlob, "sha1-9c4e442687a9959655928e338355eb85ae23ac873148f3cba90cf074ad61ccab", ErrInvalidBlobName)

	checkEq(t, HashBlobData([]byte("meow")), Blob{"sha256-404cdd7bc109c432f8cc2443b45bcfe95980f5107215c645236e577929ac3e52"})
}
