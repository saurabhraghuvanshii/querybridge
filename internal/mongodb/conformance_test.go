package mongodb

import (
	"testing"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter/conformance"
)

func TestConformance(t *testing.T) { conformance.Run(t, Adapter{}) }
