import CoreGraphics
import ImageIO
import UniformTypeIdentifiers
import XCTest

@testable import ImageCompressorCore

/// 窗口底图导入路径的回归钉：`downscaledJPEG` 必须把大图压到长边 ≤ 目标、且输出是 JPEG。
final class ImageCompressorCoreTests: XCTestCase {

    private func makeJPEG(width: Int, height: Int) -> Data {
        let space = CGColorSpaceCreateDeviceRGB()
        let ctx = CGContext(
            data: nil, width: width, height: height,
            bitsPerComponent: 8, bytesPerRow: 0, space: space,
            bitmapInfo: CGImageAlphaInfo.noneSkipLast.rawValue
        )!
        ctx.setFillColor(CGColor(red: 0.2, green: 0.5, blue: 0.8, alpha: 1))
        ctx.fill(CGRect(x: 0, y: 0, width: width, height: height))
        let image = ctx.makeImage()!

        let out = NSMutableData()
        let dest = CGImageDestinationCreateWithData(out, UTType.jpeg.identifier as CFString, 1, nil)!
        CGImageDestinationAddImage(dest, image, nil)
        XCTAssertTrue(CGImageDestinationFinalize(dest))
        return out as Data
    }

    func testDownscaledJPEGClampsLongEdgeAndStaysJPEG() {
        let input = makeJPEG(width: 4000, height: 3000)
        let output = ImageCompressor.downscaledJPEG(input, maxPixel: 192)
        let data = try! XCTUnwrap(output)

        let source = try! XCTUnwrap(CGImageSourceCreateWithData(data as CFData, nil))
        XCTAssertEqual(CGImageSourceGetType(source), UTType.jpeg.identifier as CFString)

        let props = try! XCTUnwrap(
            CGImageSourceCopyPropertiesAtIndex(source, 0, nil) as? [CFString: Any]
        )
        let width = (props[kCGImagePropertyPixelWidth] as? NSNumber)?.doubleValue ?? 0
        let height = (props[kCGImagePropertyPixelHeight] as? NSNumber)?.doubleValue ?? 0
        XCTAssertLessThanOrEqual(max(width, height), 192)
        XCTAssertEqual(max(width, height), 192, accuracy: 1)
        // 压完必然比 4000px 的输入小得多
        XCTAssertLessThan(data.count, input.count)
    }

    func testDownscaledJPEGIsDeterministic() {
        let input = makeJPEG(width: 800, height: 600)
        let a = ImageCompressor.downscaledJPEG(input, maxPixel: 192)
        let b = ImageCompressor.downscaledJPEG(input, maxPixel: 192)
        XCTAssertNotNil(a)
        XCTAssertEqual(a, b, "同一输入两次编码应稳定——否则文件名里的内容哈希去重会失效")
    }

    /// 随机噪声图：JPEG 压不小，能走到 shrink 的完整「解码 + 缩放 + 重编码」分支。
    private func makeNoisyJPEG(width: Int, height: Int) -> Data {
        let bytesPerRow = width * 4
        var pixels = [UInt8](repeating: 255, count: bytesPerRow * height)
        var seed: UInt64 = 0x9E3779B97F4A7C15
        for i in stride(from: 0, to: pixels.count, by: 4) {
            seed = seed &* 6364136223846793005 &+ 1442695040888963407
            pixels[i] = UInt8((seed >> 33) & 0xFF)
            pixels[i + 1] = UInt8((seed >> 41) & 0xFF)
            pixels[i + 2] = UInt8((seed >> 49) & 0xFF)
        }

        let out = NSMutableData()
        pixels.withUnsafeMutableBytes { buf in
            let ctx = CGContext(
                data: buf.baseAddress, width: width, height: height,
                bitsPerComponent: 8, bytesPerRow: bytesPerRow,
                space: CGColorSpaceCreateDeviceRGB(),
                bitmapInfo: CGImageAlphaInfo.noneSkipLast.rawValue
            )!
            let image = ctx.makeImage()!
            let dest = CGImageDestinationCreateWithData(out, UTType.jpeg.identifier as CFString, 1, nil)!
            CGImageDestinationAddImage(
                dest, image,
                [kCGImageDestinationLossyCompressionQuality: 0.9] as CFDictionary
            )
            XCTAssertTrue(CGImageDestinationFinalize(dest))
        }
        return out as Data
    }

    /// 上传前压缩的默认长边：3000×2000 → 1600，且压完更小（对齐服务端 InlineMaxEdge）。
    func testShrinkClampsToDefault1600() {
        XCTAssertEqual(ImageCompressor.maxPixel, 1600)

        let input = makeNoisyJPEG(width: 3000, height: 2000)
        let output = try! XCTUnwrap(ImageCompressor.shrink(input), "3000×2000 JPEG 应被压缩")

        let source = try! XCTUnwrap(CGImageSourceCreateWithData(output as CFData, nil))
        XCTAssertEqual(CGImageSourceGetType(source), UTType.jpeg.identifier as CFString)
        let props = try! XCTUnwrap(
            CGImageSourceCopyPropertiesAtIndex(source, 0, nil) as? [CFString: Any]
        )
        let width = (props[kCGImagePropertyPixelWidth] as? NSNumber)?.doubleValue ?? 0
        let height = (props[kCGImagePropertyPixelHeight] as? NSNumber)?.doubleValue ?? 0
        XCTAssertEqual(max(width, height), 1600, accuracy: 1)
        XCTAssertLessThan(output.count, input.count)
    }
}
