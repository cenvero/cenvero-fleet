// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Microsoft.UI.Xaml.Input;
using Windows.System;

namespace Fleet.App.Views;

/// <summary>Finds a server, a playbook or something to do, from anywhere: Ctrl+K.</summary>
public sealed partial class SearchView : UserControl
{
    private const int Most = 8;
    private DependencyObject? before;

    public SearchView()
    {
        InitializeComponent();
        Controls.Spoken.Follow(Found);
    }

    /// <summary>Everything that can be found.</summary>
    public Func<IEnumerable<Finding>>? Asked { get; set; }

    public void Open(string text)
    {
        if (Visibility == Visibility.Collapsed) before = FocusManager.GetFocusedElement(XamlRoot) as DependencyObject;
        Visibility = Visibility.Visible;
        Words.Text = text;
        Words.SelectionStart = text.Length;
        Look();
        // It has no size yet, and so no focus either.
        DispatcherQueue.TryEnqueue(() => Words.Focus(FocusState.Programmatic));
    }

    public void Close()
    {
        if (Visibility == Visibility.Collapsed) return;
        Visibility = Visibility.Collapsed;
        (before as Control)?.Focus(FocusState.Programmatic);
        before = null;
    }

    private void Look()
    {
        var words = Words.Text.Split(' ', StringSplitOptions.RemoveEmptyEntries);
        var all = (Asked?.Invoke() ?? []).Where(f => Array.TrueForAll(words, w => $"{f.Title} {f.Hint}".Contains(w, StringComparison.CurrentCultureIgnoreCase)));
        // Without a word: what one does most, not the first letters of the alphabet.
        List<Finding> found = words.Length == 0
            ? [.. all.TakeLast(5).SkipLast(1).Concat(all.Where(f => f.Glyph == "\uE977")).Take(Most)]
            : [.. all.OrderBy(f => !f.Title.StartsWith(words[0], StringComparison.CurrentCultureIgnoreCase)).Take(Most)];
        Found.ItemsSource = found;
        Found.SelectedIndex = found.Count > 0 ? 0 : -1;
        (Found.Visibility, Nothing.Visibility) = found.Count > 0 ? (Visibility.Visible, Visibility.Collapsed) : (Visibility.Collapsed, Visibility.Visible);
    }

    private void Do(object? item)
    {
        if (item is not Finding finding) return;
        Close();
        finding.Do();
    }

    private void Typed(object sender, TextChangedEventArgs args) => Look();
    private void Clicked(object sender, ItemClickEventArgs args) => Do(args.ClickedItem);

    private void Key(object sender, KeyRoutedEventArgs args)
    {
        switch (args.Key)
        {
            case VirtualKey.Escape: Close(); break;
            case VirtualKey.Enter: Do(Found.SelectedItem); break;
            case VirtualKey.Down: Choose(1); break;
            case VirtualKey.Up: Choose(-1); break;
            default: return;
        }
        args.Handled = true;
    }

    private void Choose(int step)
    {
        if (Found.Items.Count == 0) return;
        Found.SelectedIndex = (Found.SelectedIndex + step + Found.Items.Count) % Found.Items.Count;
        Found.ScrollIntoView(Found.SelectedItem);
    }

    private void Outside(object sender, TappedRoutedEventArgs args) => Close();
    private void Inside(object sender, TappedRoutedEventArgs args) => args.Handled = true;
}
