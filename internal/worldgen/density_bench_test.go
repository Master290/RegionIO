package worldgen

import (
	"sync/atomic"
	"testing"
)

func BenchmarkFinalDensity(b *testing.B) {
	od, err := LoadOverworldFinalDensity(0)
	if err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = od.Final.Compute(FunctionContext{X: float64(i & 255), Y: 64, Z: float64(i >> 8)})
	}
}

func BenchmarkCornerGrid(b *testing.B) {
	od, err := LoadOverworldFinalDensity(12345)
	if err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		baseX := (i % 16) * 16
		baseZ := (i / 16) * 16
		for ix := 0; ix <= 4; ix++ {
			wx := float64(baseX + ix*4)
			for iy := 0; iy <= 48; iy++ {
				wy := float64(-64 + iy*8)
				for iz := 0; iz <= 4; iz++ {
					ctx := FunctionContext{X: wx, Y: wy, Z: float64(baseZ + iz*4)}
					for _, node := range od.Interpolated {
						_ = node.Inner.Compute(ctx)
					}
				}
			}
		}
	}
}

func BenchmarkSampleColumn2DChunk(b *testing.B) {
	od, err := LoadOverworldFinalDensity(12345)
	if err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		baseX := (i % 16) * 16
		baseZ := (i / 16) * 16
		for lx := 0; lx < 16; lx++ {
			for lz := 0; lz < 16; lz++ {
				_ = SampleColumn2D(od, 63, baseX+lx, baseZ+lz)
			}
		}
	}
}

func BenchmarkEndIslandDFParallel(b *testing.B) {
	df := NewEndIslandDF(12345)
	// Warm up a typical 4x4 chunk area.
	for x := 1024; x < 1088; x += 8 {
		for z := 0; z < 64; z += 8 {
			_ = df.Compute(FunctionContext{X: float64(x), Y: 64, Z: float64(z)})
		}
	}
	b.ResetTimer()
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			x := 1024 + (i & 63)
			z := (i >> 6) & 63
			_ = df.Compute(FunctionContext{X: float64(x), Y: 64, Z: float64(z)})
			i++
		}
	})
}

func BenchmarkNewAquifer(b *testing.B) {
	od, err := LoadOverworldFinalDensity(12345)
	if err != nil {
		b.Fatal(err)
	}
	picker := OverworldFluidPicker(od.SeaLevel)
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		aq := NewAquifer(od, i%32, i/32, picker)
		ReleaseAquifer(aq)
	}
}

func BenchmarkNewAquiferParallel(b *testing.B) {
	od, err := LoadOverworldFinalDensity(12345)
	if err != nil {
		b.Fatal(err)
	}
	picker := OverworldFluidPicker(od.SeaLevel)
	var seq atomic.Int64
	b.ResetTimer()
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			n := int(seq.Add(1))
			aq := NewAquifer(od, n%32, n/32, picker)
			ReleaseAquifer(aq)
		}
	})
}
