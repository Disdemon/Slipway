import { closestCenter, DndContext, KeyboardSensor, PointerSensor, useSensor, useSensors, type DragEndEvent, type DraggableSyntheticListeners, type Modifier } from '@dnd-kit/core'
import { arrayMove, SortableContext, sortableKeyboardCoordinates, useSortable, verticalListSortingStrategy } from '@dnd-kit/sortable'
import { CSS } from '@dnd-kit/utilities'
import { useLayoutEffect } from 'react'

// Drag is what a row of a list needs to be dragged.
export type Drag = { ref: (e: HTMLElement | null) => void; listeners: DraggableSyntheticListeners; describedBy: string; move?: string; transition?: string; held: boolean }

const pointer = { activationConstraint: { distance: 6 } }
// Enter opens the row; the space bar picks it up.
const keys = { coordinateGetter: sortableKeyboardCoordinates, keyboardCodes: { start: ['Space'], cancel: ['Escape'], end: ['Space', 'Enter'] } }
const upright: Modifier[] = [({ transform }) => ({ ...transform, x: 0 })]
const spoken = { screenReaderInstructions: { draggable: 'Press space to pick it up, the arrow keys to move it, and space again to let go.' } }

// Dragging lets the rows of a list be dragged into an order. It shows nothing
// itself and tells onDrag about each row, so the rows are there before this
// file is, and stay the same elements when it comes.
export function Dragging({ names, onDrag, onOrder }: { names: string[]; onDrag: (name: string, d?: Drag) => void; onOrder: (names: string[]) => void }) {
  const sensors = useSensors(useSensor(PointerSensor, pointer), useSensor(KeyboardSensor, keys))
  // Letting go is a click on the link, too.
  const stop = () => window.setTimeout(() => window.removeEventListener('click', still, true), 50)
  const end = ({ active, over }: DragEndEvent) => {
    stop()
    if (over && active.id !== over.id) onOrder(arrayMove(names, names.indexOf(String(active.id)), names.indexOf(String(over.id))))
  }
  return (
    <DndContext sensors={sensors} collisionDetection={closestCenter} modifiers={upright} accessibility={spoken}
      onDragStart={() => window.addEventListener('click', still, true)} onDragEnd={end} onDragCancel={stop}>
      <SortableContext items={names} strategy={verticalListSortingStrategy}>
        {names.map((n) => <Item key={n} name={n} onDrag={onDrag} />)}
      </SortableContext>
    </DndContext>
  )
}

const still = (e: Event) => e.preventDefault()

function Item({ name, onDrag }: { name: string; onDrag: (name: string, d?: Drag) => void }) {
  const { setNodeRef: ref, listeners, attributes, transform, transition, isDragging: held } = useSortable({ id: name })
  const describedBy = attributes['aria-describedby']
  const move = CSS.Translate.toString(transform)
  useLayoutEffect(() => onDrag(name, { ref, listeners, describedBy, move, transition, held }), [name, onDrag, ref, listeners, describedBy, move, transition, held])
  useLayoutEffect(() => () => onDrag(name), [name, onDrag])
  return null
}
