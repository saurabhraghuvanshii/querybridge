package searchapi

import (
	"testing"

	"github.com/saurabhraghuvanshii/querybridge/pkg/adapter/conformance"
)

func TestConformance(t *testing.T) { conformance.Run(t, Adapter{}) }
