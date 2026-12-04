// Minimal ISO/IEC 18004 QR Code Matrix Encoder (Versions 1-10, Byte Mode, ECC-L)
// Zero external dependencies; produces crisp SVG path modules.

interface VersionSpec {
  totalCodewords: number
  ecCodewordsPerBlock: number
  dataBlocks: number[]
  alignCenters: number[]
}

const VERSION_SPECS: Record<number, VersionSpec> = {
  1: { totalCodewords: 26, ecCodewordsPerBlock: 7, dataBlocks: [19], alignCenters: [] },
  2: { totalCodewords: 44, ecCodewordsPerBlock: 10, dataBlocks: [34], alignCenters: [6, 18] },
  3: { totalCodewords: 70, ecCodewordsPerBlock: 15, dataBlocks: [55], alignCenters: [6, 22] },
  4: { totalCodewords: 100, ecCodewordsPerBlock: 20, dataBlocks: [80], alignCenters: [6, 26] },
  5: { totalCodewords: 134, ecCodewordsPerBlock: 26, dataBlocks: [108], alignCenters: [6, 30] },
  6: { totalCodewords: 172, ecCodewordsPerBlock: 18, dataBlocks: [68, 68], alignCenters: [6, 34] },
  7: { totalCodewords: 196, ecCodewordsPerBlock: 20, dataBlocks: [78, 78], alignCenters: [6, 22, 38] },
  8: { totalCodewords: 242, ecCodewordsPerBlock: 24, dataBlocks: [97, 97], alignCenters: [6, 24, 42] },
  9: { totalCodewords: 292, ecCodewordsPerBlock: 30, dataBlocks: [116, 116], alignCenters: [6, 26, 46] },
  10: { totalCodewords: 346, ecCodewordsPerBlock: 18, dataBlocks: [68, 68, 69, 69], alignCenters: [6, 28, 50] },
}

function gfMul(x: number, y: number): number {
  let z = 0
  for (let i = 7; i >= 0; i--) {
    z = (z << 1) ^ ((z >> 7) * 0x11d)
    z ^= ((y >> i) & 1) * x
  }
  return z
}

function reedSolomonDivisor(degree: number): Uint8Array {
  const result = new Uint8Array(degree)
  result[degree - 1] = 1
  let root = 1
  for (let i = 0; i < degree; i++) {
    for (let j = 0; j < degree; j++) {
      result[j] = gfMul(result[j], root)
      if (j + 1 < degree) {
        result[j] ^= result[j + 1]
      }
    }
    root = gfMul(root, 0x02)
  }
  return result
}

function reedSolomonRemainder(data: Uint8Array, divisor: Uint8Array): Uint8Array {
  const result = new Uint8Array(divisor.length)
  for (const b of data) {
    const factor = b ^ result[0]
    result.copyWithin(0, 1)
    result[divisor.length - 1] = 0
    for (let i = 0; i < divisor.length; i++) {
      result[i] ^= gfMul(divisor[i], factor)
    }
  }
  return result
}

export function encodeQrMatrix(text: string): boolean[][] | null {
  const bytes = new TextEncoder().encode(text)
  if (bytes.length === 0) return null

  let version = 0
  for (let v = 1; v <= 10; v++) {
    const spec = VERSION_SPECS[v]
    const dataCapacityBytes = spec.dataBlocks.reduce((acc, n) => acc + n, 0)
    const countBits = v <= 9 ? 8 : 16
    const neededBits = 4 + countBits + bytes.length * 8
    if (neededBits <= dataCapacityBytes * 8) {
      version = v
      break
    }
  }
  if (version === 0) return null

  const spec = VERSION_SPECS[version]
  const dataCapacityBytes = spec.dataBlocks.reduce((acc, n) => acc + n, 0)
  const bitBuf: number[] = []
  const pushBits = (val: number, len: number) => {
    for (let i = len - 1; i >= 0; i--) {
      bitBuf.push((val >>> i) & 1)
    }
  }

  // Byte mode indicator (0100) + character count
  pushBits(0b0100, 4)
  pushBits(bytes.length, version <= 9 ? 8 : 16)
  for (const b of bytes) pushBits(b, 8)

  // Terminator + byte alignment + pad codewords
  const maxBits = dataCapacityBytes * 8
  pushBits(0, Math.min(4, maxBits - bitBuf.length))
  while (bitBuf.length % 8 !== 0) bitBuf.push(0)

  const dataWords = new Uint8Array(dataCapacityBytes)
  for (let i = 0; i < bitBuf.length / 8; i++) {
    let byte = 0
    for (let j = 0; j < 8; j++) {
      byte = (byte << 1) | bitBuf[i * 8 + j]
    }
    dataWords[i] = byte
  }
  let padToggle = 0
  for (let i = bitBuf.length / 8; i < dataCapacityBytes; i++) {
    dataWords[i] = padToggle % 2 === 0 ? 0xec : 0x11
    padToggle++
  }

  // Split into blocks & compute ECC
  const divisor = reedSolomonDivisor(spec.ecCodewordsPerBlock)
  const blocksData: Uint8Array[] = []
  const blocksEc: Uint8Array[] = []
  let offset = 0
  for (const blockLen of spec.dataBlocks) {
    const slice = dataWords.slice(offset, offset + blockLen)
    offset += blockLen
    blocksData.push(slice)
    blocksEc.push(reedSolomonRemainder(slice, divisor))
  }

  // Interleave data + ECC codewords
  const allCodewords: number[] = []
  const maxBlockLen = Math.max(...spec.dataBlocks)
  for (let i = 0; i < maxBlockLen; i++) {
    for (const blk of blocksData) {
      if (i < blk.length) allCodewords.push(blk[i])
    }
  }
  for (let i = 0; i < spec.ecCodewordsPerBlock; i++) {
    for (const ec of blocksEc) {
      allCodewords.push(ec[i])
    }
  }

  const size = version * 4 + 17
  const modules: boolean[][] = Array.from({ length: size }, () => Array(size).fill(false))
  const isFunc: boolean[][] = Array.from({ length: size }, () => Array(size).fill(false))

  const setFunc = (r: number, c: number, dark: boolean) => {
    if (r >= 0 && r < size && c >= 0 && c < size) {
      modules[r][c] = dark
      isFunc[r][c] = true
    }
  }

  // Timing patterns
  for (let i = 0; i < size; i++) {
    setFunc(6, i, i % 2 === 0)
    setFunc(i, 6, i % 2 === 0)
  }

  // Finder patterns + separators (top-left, top-right, bottom-left)
  const drawFinder = (centerR: number, centerC: number) => {
    for (let dy = -4; dy <= 4; dy++) {
      for (let dx = -4; dx <= 4; dx++) {
        const dist = Math.max(Math.abs(dx), Math.abs(dy))
        const r = centerR + dy
        const c = centerC + dx
        if (r >= 0 && r < size && c >= 0 && c < size) {
          setFunc(r, c, dist !== 2 && dist !== 4)
        }
      }
    }
  }
  drawFinder(3, 3)
  drawFinder(3, size - 4)
  drawFinder(size - 4, 3)

  // Alignment patterns
  const centers = spec.alignCenters
  for (let i = 0; i < centers.length; i++) {
    for (let j = 0; j < centers.length; j++) {
      if (
        (i === 0 && j === 0) ||
        (i === 0 && j === centers.length - 1) ||
        (i === centers.length - 1 && j === 0)
      ) {
        continue
      }
      const cr = centers[i]
      const cc = centers[j]
      for (let dy = -2; dy <= 2; dy++) {
        for (let dx = -2; dx <= 2; dx++) {
          setFunc(cr + dy, cc + dx, Math.max(Math.abs(dx), Math.abs(dy)) !== 1)
        }
      }
    }
  }

  // Reserve format bits & dark module
  const drawFormatBits = (mask: number) => {
    const data = (0b01 << 3) | mask // ECC Level L = 01
    let rem = data
    for (let i = 0; i < 10; i++) {
      rem = (rem << 1) ^ ((rem >>> 9) * 0x537)
    }
    const bits = ((data << 10) | rem) ^ 0x5412
    const bit = (idx: number) => ((bits >>> idx) & 1) !== 0

    for (let i = 0; i <= 5; i++) setFunc(i, 8, bit(i))
    setFunc(7, 8, bit(6))
    setFunc(8, 8, bit(7))
    setFunc(8, 7, bit(8))
    for (let i = 9; i < 15; i++) setFunc(8, 14 - i, bit(i))

    for (let i = 0; i < 8; i++) setFunc(8, size - 1 - i, bit(i))
    for (let i = 8; i < 15; i++) setFunc(size - 15 + i, 8, bit(i))
    setFunc(size - 8, 8, true)
  }
  drawFormatBits(0)

  // Version bits (V7+)
  if (version >= 7) {
    let rem = version
    for (let i = 0; i < 12; i++) {
      rem = (rem << 1) ^ ((rem >>> 11) * 0x1f25)
    }
    const bits = (version << 12) | rem
    for (let i = 0; i < 18; i++) {
      const dark = ((bits >>> i) & 1) !== 0
      const a = size - 11 + (i % 3)
      const b = Math.floor(i / 3)
      setFunc(b, a, dark)
      setFunc(a, b, dark)
    }
  }

  // Place codewords in zigzag columns
  let bitIdx = 0
  for (let right = size - 1; right >= 1; right -= 2) {
    if (right === 6) right = 5
    const upward = ((right + 1) & 2) === 0
    for (let vert = 0; vert < size; vert++) {
      const r = upward ? size - 1 - vert : vert
      for (let j = 0; j < 2; j++) {
        const c = right - j
        if (!isFunc[r][c]) {
          let dark = false
          if (bitIdx < allCodewords.length * 8) {
            const byte = allCodewords[bitIdx >>> 3]
            dark = ((byte >>> (7 - (bitIdx & 7))) & 1) !== 0
            bitIdx++
          }
          modules[r][c] = dark
        }
      }
    }
  }

  // Apply mask 0: (r + c) % 2 === 0 on data modules & redraw format bits
  for (let r = 0; r < size; r++) {
    for (let c = 0; c < size; c++) {
      if (!isFunc[r][c] && (r + c) % 2 === 0) {
        modules[r][c] = !modules[r][c]
      }
    }
  }
  drawFormatBits(0)

  return modules
}

export function buildQrSvgPath(matrix: boolean[][], margin = 2): { viewBox: string; d: string } {
  const size = matrix.length
  const total = size + margin * 2
  const parts: string[] = []
  for (let r = 0; r < size; r++) {
    for (let c = 0; c < size; c++) {
      if (matrix[r][c]) {
        parts.push(`M${c + margin},${r + margin}h1v1h-1z`)
      }
    }
  }
  return {
    viewBox: `0 0 ${total} ${total}`,
    d: parts.join(''),
  }
}
