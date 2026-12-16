import { type Frame, Recorder } from './recorder'

const frame: Frame = { image: '', width: 800, height: 600 }

describe('Recorder', () => {
  it('keeps at most 100 frames, and counts the rest', () => {
    const recorder = new Recorder()
    recorder.start('s')
    for (let i = 0; i < 103; i++) {
      recorder.add('s', frame)
    }
    expect(recorder.frames('s').frames).toHaveLength(100)
    expect(recorder.frames('s').dropped).toBe(3)
  })

  it('keeps the frames when it stops, and drops them on clear', () => {
    const recorder = new Recorder()
    recorder.start('s')
    recorder.add('s', frame)
    recorder.stop('s')
    expect(recorder.recording('s')).toBe(false)
    expect(recorder.frames('s').frames).toHaveLength(1)
    recorder.clear('s')
    expect(recorder.frames('s').frames).toHaveLength(0)
    expect(recorder.recording('t')).toBe(false)
  })
})
