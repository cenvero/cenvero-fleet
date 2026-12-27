// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Microsoft.UI.Xaml.Input;
using Microsoft.UI.Xaml.Media;
using Windows.System;

namespace Fleet.App.Controls;

/// <summary>Many things that are one stop of the Tab key, such as the circles of the tree. Inside, the arrows move.</summary>
public interface IOneStop
{
    Control? Stop { get; }
}

/// <summary>
/// What stands above the lines of a list belongs to the list, and a list is one stop of the Tab
/// key. So the way through it is told here: first what is above, one after the other, then the lines.
/// </summary>
internal sealed class ListKeys
{
    private readonly ListViewBase list;
    private readonly DependencyObject above;

    public ListKeys(ListViewBase list, DependencyObject above)
    {
        (this.list, this.above) = (list, above);
        list.GettingFocus += Entered;
        list.SelectionChanged += (_, _) => { if (list.SelectedItem is { } now) last = now; };
    }

    /// <summary>What was picked last, to go on from there when nothing is picked any more.</summary>
    private object? last;

    /// <summary>Goes on from where the focus is; false when Windows shall decide.</summary>
    public bool Step(object from)
    {
        if (list.Header is null) return false;
        var back = Microsoft.UI.Input.InputKeyboardSource.GetKeyStateForCurrentThread(VirtualKey.Shift).HasFlag(global::Windows.UI.Core.CoreVirtualKeyStates.Down);
        var stops = Stops();
        var at = stops.FindIndex(s => Inside(from as DependencyObject, s));
        if (at < 0) return back && stops.Count > 0 && stops[^1].Focus(FocusState.Keyboard);
        if (back) return at > 0 && stops[at - 1].Focus(FocusState.Keyboard);
        if (at + 1 < stops.Count) return stops[at + 1].Focus(FocusState.Keyboard);
        return Enter(FocusState.Keyboard);
    }

    /// <summary>Into the lines: to what is or was picked, else to the first. Nothing is picked by that.</summary>
    public bool Enter(FocusState how)
    {
        if (list.Items.Count == 0) return false;
        var line = list.SelectedItem ?? (last is not null && list.Items.Contains(last) ? last : list.Items[0]);
        list.ScrollIntoView(line);
        list.UpdateLayout();
        return (list.ContainerFromItem(line) as Control ?? list).Focus(how);
    }

    private void Entered(UIElement sender, GettingFocusEventArgs args)
    {
        if (list.Header is null || args.Direction != FocusNavigationDirection.Next || Inside(args.OldFocusedElement, list)) return;
        if (Stops() is [var first, ..]) args.TrySetNewFocusedElement(first);
    }

    private List<Control> Stops()
    {
        List<Control> stops = [];
        void Walk(DependencyObject item)
        {
            if (item is UIElement { Visibility: Visibility.Collapsed }) return;
            if (item is IOneStop one) { if (one.Stop is { } knob) stops.Add(knob); return; }
            if (item is Control { IsTabStop: true, IsEnabled: true } stop) { stops.Add(stop); return; }
            for (var i = 0; i < VisualTreeHelper.GetChildrenCount(item); i++) Walk(VisualTreeHelper.GetChild(item, i));
        }
        Walk(above);
        return stops;
    }

    private static bool Inside(DependencyObject? item, DependencyObject place)
    {
        for (var outer = VisualTreeHelper.GetParent(place); outer is not null; outer = VisualTreeHelper.GetParent(outer)) if (outer is IOneStop) { place = outer; break; }
        for (; item is not null; item = VisualTreeHelper.GetParent(item)) if (ReferenceEquals(item, place)) return true;
        return false;
    }
}
